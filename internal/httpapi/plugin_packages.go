package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// PluginPackages owns room-lifetime release caching, operation admission and
// replay. It uses the launcher's filesystem primitives for publication.
type PluginPackages struct {
	// ConfigInstalled loads settings after room publication, before enable/restart.
	ConfigInstalled func(string)
	root            string
	coreVersion     string
	apiBase         string
	client          *http.Client
	admin           PluginAdministration
	registry        *plugins.Registry
	mu              sync.Mutex
	active          string
	controls        map[string]int
	answers         map[string]packageAnswer
	catalogMu       sync.Mutex
	catalog         packageacquire.PluginCatalog
	catalogAt       time.Time
	stageMu         sync.Mutex
	checking        bool
	staged          *stagedPluginPackage
	publish         func(context.Context, string, string, plugininstall.Source) (plugininstall.Result, error)
	now             func() time.Time
}
type packageAnswer struct {
	body    string
	value   any
	failure *apiError
}
type installPluginReleaseRequest struct {
	PluginID string `json:"plugin_id"`
	Version  string `json:"version"`
	Key      string `json:"idempotency_key"`
}
type removePluginRequest struct {
	Key string `json:"idempotency_key"`
}
type pluginInstallAnswer struct {
	Plugin       plugins.PluginStatus `json:"plugin"`
	Outcome      string               `json:"outcome"`
	StartFailure string               `json:"start_failure,omitempty"`
}

var packageKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

func NewPluginPackages(root, coreVersion string, admin PluginAdministration, registry *plugins.Registry) *PluginPackages {
	return &PluginPackages{publish: plugininstall.InstallBundleLocked, root: root, coreVersion: coreVersion, apiBase: os.Getenv("TEAMUP_RELEASE_API_BASE"), admin: admin, registry: registry, controls: map[string]int{}, answers: map[string]packageAnswer{}, now: time.Now}
}
func packageFailure(status int, code, message string) *apiError {
	return &apiError{Status: status, Code: code, Message: message}
}
func packageBusy() *apiError {
	return packageFailure(409, "plugin_operation_running", "Another plugin change is in progress. Try again when it finishes.")
}

func (p *PluginPackages) beginControl(id string) (func(), *apiError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == id {
		return nil, packageBusy()
	}
	p.controls[id]++
	return func() { p.mu.Lock(); p.controls[id]--; p.mu.Unlock() }, nil
}
func (p *PluginPackages) begin(id, key, body string) (*packageAnswer, func(), *apiError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if answer, ok := p.answers[key]; ok {
		if answer.body != body {
			return nil, nil, packageFailure(400, "invalid_request", "The idempotency key was already used for a different request.")
		}
		return &answer, nil, nil
	}
	if p.active != "" || p.controls[id] > 0 {
		return nil, nil, packageBusy()
	}
	p.active = id
	return nil, func() { p.mu.Lock(); p.active = ""; p.mu.Unlock() }, nil
}
func (p *PluginPackages) remember(key, body string, value any, failure *apiError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers[key] = packageAnswer{body: body, value: value, failure: failure}
}

func (p *PluginPackages) locks() (func(), *apiError) {
	policy, err := project.ReadLocalPolicy(p.root)
	if err != nil {
		e := mapError(err)
		return nil, &e
	}
	paths, err := localruntime.ResolvePaths(p.root, policy.ProjectID)
	if err != nil {
		e := mapError(err)
		return nil, &e
	}
	acquisition, err := localruntime.TryAcquireLifecycleLock(paths.AcquisitionLock)
	if err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, packageBusy()
		}
		e := mapError(err)
		return nil, &e
	}
	lifecycle, err := localruntime.TryAcquireLifecycleLock(paths.LifecycleLock)
	if err != nil {
		acquisition.Release()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, packageBusy()
		}
		e := mapError(err)
		return nil, &e
	}
	return func() { lifecycle.Release(); acquisition.Release() }, nil
}

func (p *PluginPackages) checkToolchain() *apiError {
	_, err := toolchain.Read(p.root)
	if err == nil {
		return nil
	}
	failure := mapError(err)
	if errors.Is(err, toolchain.ErrProjectChannelRemoved) {
		failure.Message = err.Error()
	}
	return &failure
}

func (p *PluginPackages) releases(ctx context.Context) (any, *apiError) {
	_, err := project.ReadLocalPolicy(p.root)
	if err != nil {
		e := mapError(err)
		return nil, &e
	}
	if failure := p.checkToolchain(); failure != nil {
		return nil, failure
	}
	p.catalogMu.Lock()
	defer p.catalogMu.Unlock()
	if p.catalogAt.IsZero() || time.Since(p.catalogAt) >= 10*time.Minute {
		p.catalog = packageacquire.ReadPluginCatalogAtVersion(ctx, p.client, p.apiBase, p.coreVersion)
		if p.catalog.State != "unreachable" {
			p.catalogAt = time.Now()
		} else {
			p.catalogAt = time.Time{}
		}
	}
	return p.catalog, nil
}

func (p *PluginPackages) install(ctx context.Context, actor session.Session, body installPluginReleaseRequest) (any, *apiError) {
	releaseLocks, failure := p.locks()
	if failure != nil {
		return nil, failure
	}
	defer releaseLocks()
	_, err := p.registry.Get(ctx, body.PluginID)
	installed := err == nil
	if err != nil && !errors.Is(err, plugins.ErrRegistrationNotFound) {
		e := mapPluginError(err)
		return nil, &e
	}
	var before plugins.PluginStatus
	if installed {
		before, err = p.admin.Status(ctx, body.PluginID)
		if err != nil {
			e := mapPluginError(err)
			return nil, &e
		}
	}
	name := strings.TrimPrefix(body.PluginID, "teamup.")
	if failure := p.checkToolchain(); failure != nil {
		return nil, failure
	}
	if body.Version != p.coreVersion || body.Version == "dev" {
		return nil, packageFailure(404, "release_not_found", "That version isn't available.")
	}
	release, err := packageacquire.ResolveRelease(ctx, p.client, p.apiBase, packageacquire.ChannelStable, name, body.Version)
	if err != nil {
		var status *packageacquire.ReleaseHTTPError
		if errors.As(err, &status) && status.Status != 404 {
			return nil, packageFailure(502, "release_unreachable", "Couldn't reach Teamup releases. Try again.")
		}
		if errors.As(err, &status) || errors.Is(err, packageacquire.ErrReleaseNotFound) {
			return nil, packageFailure(404, "release_not_found", "That version isn't available.")
		}
		return nil, packageFailure(502, "release_unreachable", "Couldn't reach Teamup releases. Try again.")
	}
	expected, err := packageacquire.ReleaseChecksum(ctx, p.client, release.ChecksumURL, release.ArchiveName)
	if err != nil {
		return nil, packageFailure(502, "release_unreachable", "Couldn't reach Teamup releases. Try again.")
	}
	archive, digest, cleanDownload, err := packageacquire.Download(ctx, p.client, release.ArchiveURL, filepath.Join(p.root, ".teamup"), expected)
	defer cleanDownload()
	if err != nil {
		if digest != "" && digest != expected {
			return nil, packageFailure(502, "release_checksum_mismatch", "The download didn't match its published checksum. Nothing was installed.")
		}
		return nil, packageFailure(502, "release_download_failed", "The download failed. Try again.")
	}
	kind, bundle, _, cleanBundle, err := packageacquire.Unpack(archive, filepath.Join(p.root, ".teamup"))
	defer cleanBundle()
	if err != nil {
		return nil, packageFailure(502, "release_download_failed", "The download failed. Try again.")
	}
	if kind != "plugin" {
		return nil, packageFailure(422, "release_mismatch", "This release's package doesn't match its name or version. Nothing was installed.")
	}
	manifest, err := plugins.LoadManifest(filepath.Join(bundle, "manifest.json"))
	if err != nil {
		var incompatible *plugins.ManifestProtocolError
		if errors.As(err, &incompatible) {
			return nil, packageFailure(422, "plugin_incompatible", "This version doesn't work with this Teamup. Update Teamup first.")
		}
		return nil, packageFailure(422, "release_mismatch", "This release's package doesn't match its name or version. Nothing was installed.")
	}
	if manifest.PluginID != body.PluginID || manifest.PluginVersion != release.Version {
		return nil, packageFailure(422, "release_mismatch", "This release's package doesn't match its name or version. Nothing was installed.")
	}
	_, err = plugininstall.InstallBundleLocked(ctx, p.root, bundle, plugininstall.Source{Kind: "release", Reference: name + "@" + body.Version, ArchiveSHA256: digest})
	if err != nil {
		e := mapPluginError(err)
		return nil, &e
	}
	return p.finishInstall(ctx, actor, manifest, installed, before)
}

func (p *PluginPackages) finishInstall(ctx context.Context, actor session.Session, manifest plugins.Manifest, installed bool, before plugins.PluginStatus) (any, *apiError) {
	var err error
	id := manifest.PluginID
	if p.ConfigInstalled != nil {
		p.ConfigInstalled(id)
	}
	answer := pluginInstallAnswer{Outcome: "updated_stays_off"}
	if manifest.ComponentKind == plugins.ComponentClient {
		answer.Outcome = "installed_run_in_terminal"
		if installed {
			answer.Outcome = "updated_restart_in_terminal"
		}
	} else if !installed {
		// Disabled tombstones keep their revision across remove and reinstall.
		if oldStatus, statusErr := p.admin.Status(ctx, id); statusErr == nil {
			before = oldStatus
		}
		result, startErr := p.admin.Enable(ctx, actor, id, plugins.EnableRequest{ExpectedRevision: before.EnablementRevision})
		answer.Outcome = "installed_and_started"
		if startErr != nil {
			answer.Outcome = "start_failed"
			answer.StartFailure = startErr.Error()
		} else if result.StartFailure != "" {
			answer.Outcome = "start_failed"
			answer.StartFailure = result.StartFailure
		}
	} else if before.Enabled {
		_, err = p.admin.Restart(ctx, actor, id)
		answer.Outcome = "updated_and_restarted"
		if err != nil {
			answer.Outcome = "start_failed"
			answer.StartFailure = err.Error()
		}
	}
	answer.Plugin, err = p.admin.Status(ctx, id)
	if err != nil {
		e := mapPluginError(err)
		return nil, &e
	}
	// The shared cleanup routine safely defers bundles still pinned by a room.
	plugininstall.MaintainLocked(ctx, p.root, log.Writer())
	return answer, nil
}

func (p *PluginPackages) remove(ctx context.Context, actor session.Session, id string) (any, *apiError) {
	release, failure := p.locks()
	if failure != nil {
		return nil, failure
	}
	defer release()
	if _, err := p.registry.Get(ctx, id); err != nil {
		if errors.Is(err, plugins.ErrRegistrationNotFound) {
			return nil, packageFailure(404, "plugin_not_found", "This plugin isn't installed.")
		}
		e := mapPluginError(err)
		return nil, &e
	}
	status, err := p.admin.Status(ctx, id)
	if err != nil {
		e := mapPluginError(err)
		return nil, &e
	}
	if status.Enabled {
		if _, err := p.admin.Disable(ctx, actor, id); err != nil {
			return nil, packageFailure(502, "plugin_stop_failed", "It couldn't be disabled, so it wasn't removed. Try again.")
		}
	}
	if _, err := p.registry.Unregister(ctx, id); err != nil {
		e := mapPluginError(err)
		return nil, &e
	}
	plugininstall.MaintainLocked(ctx, p.root, log.Writer())
	return map[string]string{"plugin_id": id}, nil
}

func (server *Server) listPluginReleases(w http.ResponseWriter, r *http.Request, s session.Session, _ chatActor) {
	if !requirePluginOperator(w, s) {
		return
	}
	if err := requireEmptyBody(r); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	if server.pluginPackages == nil {
		writePluginAdministrationUnavailable(w)
		return
	}
	value, failure := server.pluginPackages.releases(r.Context())
	writePackageAnswer(w, value, failure)
}
func writePackageAnswer(w http.ResponseWriter, value any, failure *apiError) {
	if failure != nil {
		writeError(w, *failure)
	} else {
		writeJSON(w, 200, value)
	}
}
func (server *Server) installPluginRelease(w http.ResponseWriter, r *http.Request, s session.Session, _ chatActor) {
	if !requirePluginOperator(w, s) {
		return
	}
	var body installPluginReleaseRequest
	if err := decodeStrict(r, &body); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	if (body.PluginID != "teamup.webui" && body.PluginID != "teamup.session-manager") || len(body.Version) == 0 || len(body.Version) > 64 || !packageKeyPattern.MatchString(body.Key) {
		writeError(w, invalidRequest(errors.New("invalid plugin release request")))
		return
	}
	encoded, _ := json.Marshal(body)
	server.runPackageOperation(w, r, s, body.PluginID, body.Key, "install:"+string(encoded), func(ctx context.Context) (any, *apiError) { return server.pluginPackages.install(ctx, s, body) })
}
func (server *Server) removePlugin(w http.ResponseWriter, r *http.Request, s session.Session, id string) {
	var body removePluginRequest
	if err := decodeStrict(r, &body); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	if !packageKeyPattern.MatchString(body.Key) {
		writeError(w, invalidRequest(errors.New("invalid idempotency_key")))
		return
	}
	server.runPackageOperation(w, r, s, id, body.Key, "remove:"+id, func(ctx context.Context) (any, *apiError) { return server.pluginPackages.remove(ctx, s, id) })
}
func (server *Server) runPackageOperation(w http.ResponseWriter, r *http.Request, s session.Session, id, key, body string, act func(context.Context) (any, *apiError)) {
	p := server.pluginPackages
	if p == nil {
		writePluginAdministrationUnavailable(w)
		return
	}
	replay, finish, failure := p.begin(id, key, body)
	if failure != nil {
		if strings.HasPrefix(body, "package:") {
			writeSourceError(w, *failure)
		} else {
			writeError(w, *failure)
		}
		return
	}
	if replay != nil {
		if replay.failure != nil && strings.HasPrefix(body, "package:") {
			writeSourceError(w, *replay.failure)
			return
		}
		writePackageAnswer(w, replay.value, replay.failure)
		return
	}
	defer finish()
	// Once admitted, finish publication even if the browser loses the answer.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
	defer cancel()
	value, failure := act(ctx)
	p.remember(key, body, value, failure)
	if failure != nil && strings.HasPrefix(body, "package:") {
		writeSourceError(w, *failure)
		return
	}
	writePackageAnswer(w, value, failure)
}

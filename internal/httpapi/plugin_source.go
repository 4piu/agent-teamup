package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/toolchain"

	"github.com/4piu/agent-teamup/internal/project"
)

const packageByteLimit = 128 << 20

type packageSource struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
}
type stagedPluginPackage struct {
	ID               string                `json:"package_id"`
	PluginID         string                `json:"plugin_id"`
	DisplayName      string                `json:"display_name"`
	Version          string                `json:"plugin_version"`
	Kind             plugins.ComponentKind `json:"component_kind"`
	Source           packageSource         `json:"source"`
	ServedBy         *string               `json:"served_by"`
	SHA256           string                `json:"archive_sha256"`
	InstalledVersion *string               `json:"installed_version"`
	path             string
}

func (p *PluginPackages) stageDir() string {
	return filepath.Join(p.root, ".teamup", "run", "plugin-packages")
}

// Start prepares room-owned temporary storage and the opt-in test CA. It runs
// before the room publishes its socket and fails startup on a bad test seam.
func (p *PluginPackages) Start() error {
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		if path := os.Getenv("TEAMUP_TEST_PACKAGE_CA"); path != "" {
			pem, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("TEAMUP_TEST_PACKAGE_CA: %w", err)
			}
			roots, err := x509.SystemCertPool()
			if err != nil {
				return fmt.Errorf("TEAMUP_TEST_PACKAGE_CA: %w", err)
			}
			if !roots.AppendCertsFromPEM(pem) {
				return errors.New("TEAMUP_TEST_PACKAGE_CA: no certificates in PEM file")
			}
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			p.client = &http.Client{Transport: transport}
		}
	}
	if err := os.RemoveAll(p.stageDir()); err != nil {
		return err
	}
	p.stageMu.Lock()
	p.staged = nil
	p.stageMu.Unlock()
	return project.MakePrivateDirectoryTree(p.stageDir())
}

// Close is called after the HTTP server has drained admitted requests.
func (p *PluginPackages) Close() error {
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	p.staged = nil
	return os.RemoveAll(p.stageDir())
}

func sourceFailure(code string, cause error) *apiError {
	status, message := 422, "This isn't a Teamup plugin package."
	switch code {
	case "package_url_invalid":
		message = "Use an https:// address."
	case "package_upload_failed":
		status = 400
		message = "The upload didn't finish. Try again."
	case "package_too_large":
		status = 413
		message = "Plugin packages can be at most 128 MiB."
	case "package_check_running":
		status = 409
		message = "Another package is being checked. Try again when it finishes."
	case "package_download_failed":
		status = 502
		message = "Couldn't download the package. Check the address and try again."
	case "plugin_incompatible":
		message = "This version doesn't work with this Teamup. Update Teamup first."
	case "package_unsupported":
		message = "Teamup can't run this kind of plugin."
	case "package_kind_changed":
		message = "This package is a different kind of plugin from the installed one. Remove the installed one first."
	case "package_not_found":
		status = 404
		message = "This package is no longer waiting to be installed. Choose it again."
	}
	e := packageFailure(status, code, message)
	e.cause = cause
	return e
}

func (p *PluginPackages) inspectArchive(path string) (plugins.Manifest, string, func(), *apiError) {
	kind, bundle, _, clean, err := packageacquire.Unpack(path, p.stageDir())
	if err != nil || kind != "plugin" {
		return plugins.Manifest{}, "", clean, sourceFailure("package_invalid", fmt.Errorf("archive kind %q: %v", kind, err))
	}
	manifest, err := plugininstall.CheckBundle(context.Background(), bundle)
	if err != nil {
		var incompatible *plugins.ManifestProtocolError
		var content *plugininstall.ContentError
		if errors.As(err, &incompatible) {
			return manifest, "", clean, sourceFailure("plugin_incompatible", err)
		}
		if errors.As(err, &content) {
			return manifest, "", clean, sourceFailure("package_invalid", err)
		}
		mapped := sourceMapError(err)
		return manifest, "", clean, &mapped
	}
	if manifest.ComponentKind == plugins.ComponentClient && manifest.PluginID != "teamup.webui" {
		return manifest, "", clean, sourceFailure("package_unsupported", errors.New("client plugin is not teamup.webui"))
	}
	return manifest, bundle, clean, nil
}

func (p *PluginPackages) sameKind(ctx context.Context, manifest plugins.Manifest) *apiError {
	before, err := p.registry.Get(ctx, manifest.PluginID)
	if errors.Is(err, plugins.ErrRegistrationNotFound) {
		return nil
	}
	if err != nil {
		e := sourceMapPluginError(err)
		return &e
	}
	if before.ComponentKind != manifest.ComponentKind {
		return sourceFailure("package_kind_changed", fmt.Errorf("installed %s, package %s", before.ComponentKind, manifest.ComponentKind))
	}
	return nil
}

// deadlineBody resets the connection read deadline at each network read, so a
// slow but progressing upload can exceed 30 s in total. now is injected by units.
type packageDeadlineBody struct {
	io.ReadCloser
	controller *http.ResponseController
	now        func() time.Time
}

func (b packageDeadlineBody) Read(dst []byte) (int, error) {
	if err := b.controller.SetReadDeadline(b.now().Add(30 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return b.ReadCloser.Read(dst)
}

func (p *PluginPackages) stage(w http.ResponseWriter, r *http.Request) (value *stagedPluginPackage, failure *apiError) {
	// Don't let net/http drain an unfinished refused upload after its read deadline
	// has been cleared. Closing the connection also ends the proxy's body stream.
	defer func() {
		if failure != nil && isMultipartSend(r) {
			r.Close = true
			w.Header().Set("Connection", "close")
		}
	}()
	p.stageMu.Lock()
	if p.checking {
		p.stageMu.Unlock()
		return nil, sourceFailure("package_check_running", errors.New("staging in progress"))
	}
	p.checking = true
	p.stageMu.Unlock()
	defer func() { p.stageMu.Lock(); p.checking = false; p.stageMu.Unlock() }()
	if err := project.MakePrivateDirectoryTree(p.stageDir()); err != nil {
		e := sourceMapError(err)
		return nil, &e
	}
	var archive, digest string
	var source packageSource
	var servedBy *string
	cleanup := func() {}
	defer func() { cleanup() }()
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch media {
	case "application/json":
		var body struct {
			URL *string `json:"url"`
		}
		if err := decodeStrict(r, &body); err != nil {
			e := invalidSourceRequest(err)
			return nil, &e
		}
		if body.URL == nil {
			e := invalidSourceRequest(errors.New("url is required"))
			return nil, &e
		}
		if err := packageacquire.ValidatePackageURL(*body.URL); err != nil {
			return nil, sourceFailure("package_url_invalid", err)
		}
		var host string
		var err error
		archive, digest, host, cleanup, err = packageacquire.DownloadForStaging(r.Context(), p.client, *body.URL, p.stageDir())
		if err != nil {
			code := "package_download_failed"
			if errors.Is(err, packageacquire.ErrKnownPackageTooLarge) {
				code = "package_too_large"
			}
			return nil, sourceFailure(code, err)
		}
		source = packageSource{Kind: "url", Reference: *body.URL}
		servedBy = &host
	case "multipart/form-data":
		controller := http.NewResponseController(w)
		r.Body = packageDeadlineBody{ReadCloser: r.Body, controller: controller, now: p.now}
		defer controller.SetReadDeadline(time.Time{})
		reader, err := r.MultipartReader()
		if err != nil {
			e := invalidSourceRequest(err)
			return nil, &e
		}
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			e := invalidSourceRequest(errors.New("expected one package part"))
			return nil, &e
		}
		if err != nil {
			var malformed textproto.ProtocolError
			if errors.As(err, &malformed) {
				e := invalidSourceRequest(err)
				return nil, &e
			}
			return nil, sourceFailure("package_upload_failed", err)
		}
		// FileName strips directory components, so validate the original header.
		disposition, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if err != nil || disposition != "form-data" || params["name"] != "package" || !toolchain.ValidUploadName(params["filename"]) || part.Header.Get("Content-Transfer-Encoding") != "" {
			e := invalidSourceRequest(errors.New("expected one package part with a valid filename"))
			return nil, &e
		}
		file, err := project.CreatePrivateTemp(p.stageDir(), ".upload-")
		if err != nil {
			e := sourceMapError(err)
			return nil, &e
		}
		archive = file.Name()
		cleanup = func() { _ = os.Remove(archive) }
		n, copyErr := io.Copy(file, io.LimitReader(part, packageByteLimit+1))
		closeErr := file.Close()
		if n > packageByteLimit {
			return nil, sourceFailure("package_too_large", errors.New("upload exceeded 128 MiB"))
		}
		if copyErr != nil {
			return nil, sourceFailure("package_upload_failed", copyErr)
		}
		if closeErr != nil {
			e := sourceMapError(closeErr)
			return nil, &e
		}
		if _, err = reader.NextRawPart(); !errors.Is(err, io.EOF) {
			if err != nil {
				return nil, sourceFailure("package_upload_failed", err)
			}
			e := invalidSourceRequest(errors.New("expected exactly one package part"))
			return nil, &e
		}
		digest, err = toolchain.SHA256File(archive)
		if err != nil {
			e := sourceMapError(err)
			return nil, &e
		}
		source = packageSource{Kind: "upload", Reference: params["filename"]}
	default:
		e := invalidSourceRequest(errors.New("expected application/json or multipart/form-data"))
		return nil, &e
	}
	manifest, _, clean, checkFailure := p.inspectArchive(archive)
	clean()
	if checkFailure != nil {
		return nil, checkFailure
	}
	if checkFailure = p.sameKind(r.Context(), manifest); checkFailure != nil {
		return nil, checkFailure
	}
	var installed *string
	doc, err := toolchain.Read(p.root)
	if err != nil {
		e := sourceMapError(err)
		return nil, &e
	}
	if prior, ok := doc.Plugins[manifest.PluginID]; ok {
		version := prior.Version
		installed = &version
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		e := sourceMapError(err)
		return nil, &e
	}
	id := "pkg_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(random[:]))
	value = &stagedPluginPackage{ID: id, PluginID: manifest.PluginID, DisplayName: manifest.DisplayName, Version: manifest.PluginVersion, Kind: manifest.ComponentKind, Source: source, ServedBy: servedBy, SHA256: digest, InstalledVersion: installed, path: filepath.Join(p.stageDir(), id)}
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	if err := os.Rename(archive, value.path); err != nil {
		e := sourceMapError(err)
		return nil, &e
	}
	if p.staged != nil {
		_ = os.Remove(p.staged.path)
	}
	p.staged = value
	return value, nil
}

func (p *PluginPackages) discard(id string) {
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	if p.staged != nil && p.staged.ID == id {
		_ = os.Remove(p.staged.path)
		p.staged = nil
	}
}

func (p *PluginPackages) installStaged(ctx context.Context, actor session.Session, id string) (any, *apiError) {
	unlock, failure := p.locks()
	if failure != nil {
		return nil, failure
	}
	defer unlock()
	// Pin the bytes under a private name while the metadata mutex is held. DELETE
	// and a new staging remain independent of publication's lifecycle locks.
	p.stageMu.Lock()
	if p.staged == nil || p.staged.ID != id {
		p.stageMu.Unlock()
		return nil, sourceFailure("package_not_found", errors.New("no staged package with that ID"))
	}
	staged := *p.staged
	pin, err := project.CreatePrivateTemp(p.stageDir(), ".install-")
	if err != nil {
		p.stageMu.Unlock()
		e := sourceMapError(err)
		return nil, &e
	}
	pinPath := pin.Name()
	pin.Close()
	os.Remove(pinPath)
	err = os.Link(staged.path, pinPath)
	p.stageMu.Unlock()
	if err != nil {
		return nil, sourceFailure("package_not_found", err)
	}
	defer os.Remove(pinPath)
	digest, err := toolchain.SHA256File(pinPath)
	if err != nil || digest != staged.SHA256 {
		return nil, sourceFailure("package_not_found", fmt.Errorf("staged digest changed: %v", err))
	}
	manifest, bundle, clean, failure := p.inspectArchive(pinPath)
	defer clean()
	if failure != nil {
		return nil, failure
	}
	if manifest.PluginID != staged.PluginID || manifest.PluginVersion != staged.Version || manifest.ComponentKind != staged.Kind {
		return nil, sourceFailure("plugin_incompatible", errors.New("staged manifest identity changed"))
	}
	if failure = p.sameKind(ctx, manifest); failure != nil {
		return nil, failure
	}
	_, err = p.registry.Get(ctx, manifest.PluginID)
	installed := err == nil
	if err != nil && !errors.Is(err, plugins.ErrRegistrationNotFound) {
		e := sourceMapPluginError(err)
		return nil, &e
	}
	var before plugins.PluginStatus
	if installed {
		before, err = p.admin.Status(ctx, manifest.PluginID)
		if err != nil {
			e := sourceMapPluginError(err)
			return nil, &e
		}
	}
	_, err = p.publish(ctx, p.root, bundle, plugininstall.Source{Kind: staged.Source.Kind, Reference: staged.Source.Reference, ArchiveSHA256: digest})
	if err != nil {
		e := sourceMapPluginError(err)
		return nil, &e
	}
	answer, failure := p.finishInstall(ctx, actor, manifest, installed, before)
	if failure == nil {
		p.discard(id)
	}
	return answer, failure
}

func (server *Server) stagePluginPackage(w http.ResponseWriter, r *http.Request, s session.Session, _ chatActor) {
	if !requireSourceOperator(w, s) {
		return
	}
	if server.pluginPackages == nil {
		writePluginAdministrationUnavailable(w)
		return
	}
	value, failure := server.pluginPackages.stage(w, r)
	if failure != nil {
		writeSourceError(w, *failure)
		return
	}
	writeJSON(w, 201, value)
}
func (server *Server) deletePluginPackage(w http.ResponseWriter, r *http.Request, s session.Session, _ chatActor) {
	if !requireSourceOperator(w, s) {
		return
	}
	if err := requireEmptyBody(r); err != nil {
		writeSourceError(w, invalidSourceRequest(err))
		return
	}
	if server.pluginPackages == nil {
		writePluginAdministrationUnavailable(w)
		return
	}
	server.pluginPackages.discard(r.PathValue("package_id"))
	w.WriteHeader(204)
}
func (server *Server) installPluginPackage(w http.ResponseWriter, r *http.Request, s session.Session, _ chatActor) {
	if !requireSourceOperator(w, s) {
		return
	}
	action := r.PathValue("package_action")
	id, verb, ok := strings.Cut(action, ":")
	if !ok || verb != "install" {
		apiNotFound(w, r)
		return
	}
	var body removePluginRequest
	if err := decodeStrict(r, &body); err != nil {
		writeSourceError(w, invalidSourceRequest(err))
		return
	}
	if !packageKeyPattern.MatchString(body.Key) {
		writeSourceError(w, invalidSourceRequest(errors.New("invalid idempotency_key")))
		return
	}
	encoded, _ := json.Marshal(body)
	// Admission serializes plugin changes, while the target ID makes controls on
	// that plugin obey the same upload checks as a release install.
	target := id
	if p := server.pluginPackages; p != nil {
		p.stageMu.Lock()
		if p.staged != nil && p.staged.ID == id {
			target = p.staged.PluginID
		}
		p.stageMu.Unlock()
	}
	server.runPackageOperation(w, r, s, target, body.Key, "package:"+id+":"+string(encoded), func(ctx context.Context) (any, *apiError) { return server.pluginPackages.installStaged(ctx, s, id) })
}

func invalidSourceRequest(err error) apiError {
	e := invalidRequest(err)
	e.cause = err
	// Body and archive details belong to the room log, never the page.
	e.Message = "Couldn't read this request. Reload the page and try again."
	return e
}
func sourceMapError(err error) apiError {
	e := mapError(err)
	e.cause = err
	return e
}
func sourceMapPluginError(err error) apiError {
	var content *plugininstall.ContentError
	if errors.As(err, &content) {
		return *sourceFailure("package_invalid", err)
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return sourceMapError(err)
	}
	e := mapPluginError(err)
	e.cause = err
	return e
}

func writeSourceError(w http.ResponseWriter, e apiError) {
	cause := e.cause
	if cause == nil {
		cause = errors.New(e.Message)
	}
	if recorder, ok := w.(*sourceErrorWriter); ok {
		recorder.cause = cause
	} else {
		log.Printf("teamup: %s: %v", e.Code, cause)
	}
	if e.Code == "invalid_request" {
		e.Message = "Couldn't read this request. Reload the page and try again."
	}
	writeError(w, e)
}
func requireSourceOperator(w http.ResponseWriter, s session.Session) bool {
	if s.Role == session.RoleOperator {
		return true
	}
	writeSourceError(w, apiError{Status: 403, Code: "forbidden", Message: "operation is not authorized"})
	return false
}

// The source routes log refusals from the complete request pipeline.
// Unwrap preserves ResponseController's access to network read deadlines.
type sourceErrorWriter struct {
	http.ResponseWriter
	status int
	cause  error
	logged bool
}

func (w *sourceErrorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *sourceErrorWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *sourceErrorWriter) Write(data []byte) (int, error) {
	originalLength := len(data)
	if w.status >= 400 && !w.logged {
		var doc map[string]any
		if json.Unmarshal(data, &doc) == nil {
			if failure, ok := doc["error"].(map[string]any); ok {
				code, _ := failure["code"].(string)
				message, _ := failure["message"].(string)
				if code != "" {
					cause := w.cause
					if cause == nil {
						cause = errors.New(message)
					}
					log.Printf("teamup: %s: %v", code, cause)
					w.logged = true
					if w.status == 400 && code == "invalid_request" {
						failure["message"] = "Couldn't read this request. Reload the page and try again."
						normalized, err := json.Marshal(doc)
						if err != nil {
							return 0, err
						}
						data = append(normalized, '\n')
					}
				}
			}
		}
	}
	if _, err := w.ResponseWriter.Write(data); err != nil {
		return 0, err
	}
	return originalLength, nil
}

// Wrap the complete request pipeline so intent and admission refusals obey the
// same package contract as errors from the route handlers. Other routes retain
// their existing messages and logging.
func (server *Server) pluginPackageErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		source := r.Method == http.MethodPost && r.URL.Path == "/v1/plugin-packages"
		if tail, ok := strings.CutPrefix(r.URL.Path, "/v1/plugin-packages/"); ok && tail != "" && !strings.Contains(tail, "/") {
			source = r.Method == http.MethodDelete || r.Method == http.MethodPost && strings.HasSuffix(tail, ":install") && tail != ":install"
		}
		if source {
			w = &sourceErrorWriter{ResponseWriter: w}
		}
		next.ServeHTTP(w, r)
	})
}

func (server *Server) authenticatedSource(next authenticatedHandler) http.HandlerFunc {
	handler := server.authenticated(func(w http.ResponseWriter, r *http.Request, s session.Session, a chat.Actor) {
		if r.URL.RawQuery != "" {
			writeSourceError(w, invalidSourceRequest(errors.New("query parameters are not accepted by this route")))
			return
		}
		next(w, r, s, a)
	})
	return handler
}

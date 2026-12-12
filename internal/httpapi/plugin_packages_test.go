package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

type packageAdmin struct {
	registry                *plugins.Registry
	enabled                 bool
	starts, restarts, stops int
	startFailure            string
	stopFailure             bool
}

func (a *packageAdmin) Status(ctx context.Context, id string) (plugins.PluginStatus, error) {
	r, e := a.registry.Get(ctx, id)
	if e != nil {
		return plugins.PluginStatus{}, e
	}
	return plugins.PluginStatus{State: plugins.PluginStateRegistered, PluginID: id, ComponentKind: r.ComponentKind, ObservedVersion: r.ObservedVersion, Enabled: a.enabled, ManagedAdapters: []plugins.ManagedAdapter{}}, nil
}
func (a *packageAdmin) Statuses(ctx context.Context) ([]plugins.PluginStatus, error) { return nil, nil }
func (a *packageAdmin) Enable(ctx context.Context, s session.Session, id string, r plugins.EnableRequest) (plugins.EnablementResult, error) {
	a.starts++
	a.enabled = true
	return plugins.EnablementResult{StartFailure: a.startFailure}, nil
}
func (a *packageAdmin) Disable(ctx context.Context, s session.Session, id string) (plugins.EnablementResult, error) {
	a.stops++
	if a.stopFailure {
		return plugins.EnablementResult{}, errors.New("stop failed")
	}
	a.enabled = false
	return plugins.EnablementResult{}, nil
}
func (a *packageAdmin) Stop(context.Context, session.Session, string) (plugins.ProcessStatus, error) {
	panic("unexpected Stop")
}
func (a *packageAdmin) Restart(context.Context, session.Session, string) (plugins.ProcessStatus, error) {
	a.restarts++
	return plugins.ProcessStatus{}, nil
}

func packageProject(t *testing.T) (*PluginPackages, *packageAdmin) {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(root, toolchain.Document{FormatVersion: 2, Platform: toolchain.Platform, Core: toolchain.Core{Source: "local", SourceRef: root, Version: "1.2.3", Commit: "test", BuildTime: "test", ExecutableSHA256: strings.Repeat("0", 64)}}); err != nil {
		t.Fatal(err)
	}
	registry, err := plugins.NewProjectRegistry(root, plugins.ReferenceCheckerFunc(func(context.Context, string) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	admin := &packageAdmin{registry: registry}
	return NewPluginPackages(root, "1.2.3", admin, registry), admin
}
func pluginArchive(t *testing.T, id, version, kind string, protocol int) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	manifest := fmt.Sprintf(`{"manifest_version":2,"plugin_id":%q,"component_kind":%q,"display_name":"Fixture","plugin_version":%q,"protocol":{"min":%d,"max":%d},"entrypoint":{"executable":"fixture","arguments":[]},"operations":[]}`, id, kind, version, protocol, protocol)
	for _, f := range []struct {
		name, text string
		mode       int64
	}{{"manifest.json", manifest, 0600}, {"fixture", "#!/bin/sh\nexit 0\n", 0700}, {"THIRD_PARTY_NOTICES.txt", "fixture\n", 0600}} {
		if e := tw.WriteHeader(&tar.Header{Name: "bundle-" + version + "/" + f.name, Mode: f.mode, Size: int64(len(f.text))}); e != nil {
			t.Fatal(e)
		}
		if _, e := tw.Write([]byte(f.text)); e != nil {
			t.Fatal(e)
		}
	}
	if e := tw.Close(); e != nil {
		t.Fatal(e)
	}
	if e := gz.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func releaseSource(t *testing.T, p *PluginPackages, id string, data []byte, badChecksum, cutoff bool) *atomic.Int32 {
	t.Helper()
	count := &atomic.Int32{}
	var source *httptest.Server
	name := "teamup-" + strings.TrimPrefix(id, "teamup.") + "_1.2.3_" + packageacquire.Platform() + ".tar.gz"
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if badChecksum {
		digest = strings.Repeat("0", 64)
	}
	source = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			fmt.Fprintf(w, "%s  %s\n", digest, name)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".tar.gz") {
			if cutoff {
				w.Header().Set("Content-Length", fmt.Sprint(len(data)+10))
			}
			w.Write(data)
			return
		}
		if r.URL.Path == "/tags/v9.9.9" {
			http.NotFound(w, r)
			return
		}
		document := map[string]any{"tag_name": "v1.2.3", "assets": []any{map[string]string{"name": name, "browser_download_url": source.URL + "/" + name}, map[string]string{"name": name + ".sha256", "browser_download_url": source.URL + "/" + name + ".sha256"}}}
		if r.URL.Path == "/" {
			json.NewEncoder(w).Encode([]any{document})
		} else {
			json.NewEncoder(w).Encode(document)
		}
	}))
	t.Cleanup(source.Close)
	p.client = source.Client()
	p.apiBase = source.URL
	return count
}
func installBody(id string) installPluginReleaseRequest {
	return installPluginReleaseRequest{PluginID: id, Version: "1.2.3", Key: "unit"}
}
func installPrior(t *testing.T, p *PluginPackages, id, kind string) {
	t.Helper()
	root := t.TempDir()
	archive := filepath.Join(root, "bundle.tar.gz")
	if err := os.WriteFile(archive, pluginArchive(t, id, "1.0.0", kind, plugins.PluginProtocolVersion), 0600); err != nil {
		t.Fatal(err)
	}
	_, bundle, _, clean, err := packageacquire.Unpack(archive, root)
	defer clean()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plugininstall.InstallLocal(context.Background(), p.root, bundle); err != nil {
		t.Fatal(err)
	}
}

func TestPluginPackageInstallOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, kind, want string
		prior, on, fail  bool
	}{
		{"new", "service", "installed_and_started", false, false, false},
		{"on", "service", "updated_and_restarted", true, true, false},
		{"off", "service", "updated_stays_off", true, false, false},
		{"client first", "client", "installed_run_in_terminal", false, false, false},
		{"client update", "client", "updated_restart_in_terminal", true, false, false},
		{"start failed", "service", "start_failed", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a := packageProject(t)
			id := "teamup.session-manager"
			if tc.kind == "client" {
				id = "teamup.webui"
			}
			if tc.prior {
				installPrior(t, p, id, tc.kind)
			}
			a.enabled = tc.on
			if tc.fail {
				a.startFailure = "fixture start failed"
			}
			releaseSource(t, p, id, pluginArchive(t, id, "1.2.3", tc.kind, plugins.PluginProtocolVersion), false, false)
			value, failure := p.install(context.Background(), session.Session{Role: session.RoleOperator}, installBody(id))
			if failure != nil {
				t.Fatalf("%+v", failure)
			}
			answer := value.(pluginInstallAnswer)
			if answer.Outcome != tc.want || answer.Plugin.ObservedVersion != "1.2.3" {
				t.Fatalf("answer %+v", answer)
			}
			doc, e := toolchain.Read(p.root)
			if e != nil || doc.Plugins[id].Source != "release" || doc.Plugins[id].SourceRef != strings.TrimPrefix(id, "teamup.")+"@1.2.3" {
				t.Fatalf("selection %+v %v", doc, e)
			}
			if tc.kind == "client" && (a.starts != 0 || a.restarts != 0 || a.stops != 0) {
				t.Fatalf("client processes touched %+v", a)
			}
			if tc.fail && answer.StartFailure != a.startFailure {
				t.Fatalf("failure %+v", answer)
			}
		})
	}
}
func TestPluginPackageInstallFailuresSelectNothing(t *testing.T) {
	for _, tc := range []struct {
		name, id, version string
		protocol          int
		bad, cut          bool
		code              string
	}{
		{"unknown", "teamup.webui", "1.2.3", plugins.PluginProtocolVersion, false, false, "release_not_found"},
		{"checksum", "teamup.webui", "1.2.3", plugins.PluginProtocolVersion, true, false, "release_checksum_mismatch"},
		{"cutoff", "teamup.webui", "1.2.3", plugins.PluginProtocolVersion, false, true, "release_download_failed"},
		{"protocol", "teamup.webui", "1.2.3", 999, false, false, "plugin_incompatible"},
		{"version", "teamup.webui", "2.0.0", plugins.PluginProtocolVersion, false, false, "release_mismatch"},
		{"identity", "fixture.other", "1.2.3", plugins.PluginProtocolVersion, false, false, "release_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := packageProject(t)
			releaseSource(t, p, "teamup.webui", pluginArchive(t, tc.id, tc.version, "client", tc.protocol), tc.bad, tc.cut)
			body := installBody("teamup.webui")
			if tc.name == "unknown" {
				body.Version = "9.9.9"
			}
			_, failure := p.install(context.Background(), session.Session{}, body)
			if failure == nil || failure.Code != tc.code {
				t.Fatalf("failure %+v", failure)
			}
			doc, _ := toolchain.Read(p.root)
			if len(doc.Plugins) != 0 {
				t.Fatalf("selected after failure %+v", doc)
			}
		})
	}
}
func TestPluginPackageLocks(t *testing.T) {
	p, _ := packageProject(t)
	count := releaseSource(t, p, "teamup.webui", nil, false, false)
	policy, err := project.ReadLocalPolicy(p.root)
	if err != nil {
		t.Fatal(err)
	}
	paths, e := localruntime.ResolvePaths(p.root, policy.ProjectID)
	if e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{paths.AcquisitionLock, paths.LifecycleLock} {
		lock, e := localruntime.AcquireLifecycleLock(context.Background(), path)
		if e != nil {
			t.Fatal(e)
		}
		start := time.Now()
		_, failure := p.install(context.Background(), session.Session{}, installBody("teamup.webui"))
		lock.Release()
		if failure == nil || failure.Code != "plugin_operation_running" || time.Since(start) > time.Second || count.Load() != 0 {
			t.Fatalf("lock %+v", failure)
		}
	}
	_, finish, failure := p.begin("teamup.webui", "one", "first")
	if failure != nil {
		t.Fatal(failure)
	}
	defer finish()
	if _, _, f := p.begin("teamup.session-manager", "two", "second"); f == nil || f.Code != "plugin_operation_running" {
		t.Fatalf("second %+v", f)
	}
	if _, f := p.beginControl("teamup.webui"); f == nil || f.Code != "plugin_operation_running" {
		t.Fatalf("control %+v", f)
	}
}
func TestPluginPackageRemovePreservesSettings(t *testing.T) {
	for _, tc := range []struct {
		name              string
		on, fail, missing bool
	}{
		{name: "on", on: true}, {name: "off"}, {name: "stop failure", on: true, fail: true}, {name: "missing", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a := packageProject(t)
			id := "teamup.example-bridge"
			if !tc.missing {
				installPrior(t, p, id, "service")
			}
			a.enabled = tc.on
			a.stopFailure = tc.fail
			path := filepath.Join(p.root, ".teamup", "config", "plugin."+id+".json")
			os.MkdirAll(filepath.Dir(path), 0700)
			os.WriteFile(path, []byte("settings kept"), 0600)

			_, failure := p.remove(context.Background(), session.Session{}, id)
			doc, _ := toolchain.Read(p.root)
			_, selected := doc.Plugins[id]
			if tc.fail {
				if failure == nil || failure.Code != "plugin_stop_failed" || !selected {
					t.Fatalf("failure %+v selected=%v", failure, selected)
				}
				// A plugin's persistent off is Disable, so the refusal says so.
				if failure.Message != "It couldn't be disabled, so it wasn't removed. Try again." {
					t.Fatalf("failure text = %q", failure.Message)
				}
			} else if tc.missing {
				if failure == nil || failure.Code != "plugin_not_found" {
					t.Fatalf("missing %+v", failure)
				}
			} else if failure != nil || selected {
				t.Fatalf("remove %+v selected=%v", failure, selected)
			}
			data, _ := os.ReadFile(path)
			if string(data) != "settings kept" {
				t.Fatal("settings changed")
			}
		})
	}
}
func TestPluginReleaseCache(t *testing.T) {
	for _, state := range []string{"available", "none", "unreachable"} {
		t.Run(state, func(t *testing.T) {
			p, _ := packageProject(t)
			count := &atomic.Int32{}
			if state == "available" {
				count = releaseSource(t, p, "teamup.webui", nil, false, false)
			} else {
				source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					count.Add(1)
					if state == "none" {
						w.WriteHeader(404)
					} else {
						w.WriteHeader(503)
					}
				}))
				defer source.Close()
				p.apiBase = source.URL
				p.client = source.Client()
			}
			for i := 0; i < 2; i++ {
				v, e := p.releases(context.Background())
				if e != nil {
					t.Fatal(e)
				}
				b, _ := json.Marshal(v)
				if !bytes.Contains(b, []byte(`"releases_state":"`+state+`"`)) {
					t.Fatalf("catalog %s", b)
				}
			}
			want := int32(1)
			if state == "unreachable" {
				want = 2
			}
			if count.Load() != want {
				t.Fatalf("requests %d want %d", count.Load(), want)
			}
		})
	}
}

func TestPluginPackageWireReplayAndLostAnswer(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, fixture, false)
	p, admin := packageProject(t)
	fixture.server.pluginPackages = p
	fixture.server.pluginAdministration = admin
	count := releaseSource(t, p, "teamup.webui", pluginArchive(t, "teamup.webui", "1.2.3", "client", plugins.PluginProtocolVersion), false, false)
	body := `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"wire-key"}`
	first := fixture.request(http.MethodPost, "/v1/plugin-releases:install", body, operator, nil)
	if first.Code != 200 {
		t.Fatalf("install %d %s", first.Code, first.Body.String())
	}
	requests := count.Load()
	second := fixture.request(http.MethodPost, "/v1/plugin-releases:install", body, operator, nil)
	if second.Code != 200 || second.Body.String() != first.Body.String() || count.Load() != requests {
		t.Fatalf("replay %d %s requests=%d", second.Code, second.Body.String(), count.Load())
	}
	changed := strings.Replace(body, "1.2.3", "9.9.9", 1)
	if r := fixture.request(http.MethodPost, "/v1/plugin-releases:install", changed, operator, nil); r.Code != 400 {
		t.Fatalf("changed key %d %s", r.Code, r.Body.String())
	}
	if r := fixture.request(http.MethodPost, "/v1/plugins/teamup.webui:remove", `{"idempotency_key":"wire-key"}`, operator, nil); r.Code != 400 {
		t.Fatalf("cross operation key %d", r.Code)
	}
	remove := fixture.request(http.MethodPost, "/v1/plugins/teamup.webui:remove", `{"idempotency_key":"remove-key"}`, operator, nil)
	replay := fixture.request(http.MethodPost, "/v1/plugins/teamup.webui:remove", `{"idempotency_key":"remove-key"}`, operator, nil)
	if remove.Code != 200 || remove.Body.String() != replay.Body.String() {
		t.Fatalf("remove replay %d %s", replay.Code, replay.Body.String())
	}
}

func TestPluginPackageWireControlsAndRemovedRows(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, fixture, false)
	p, _ := packageProject(t)
	fixture.server.pluginPackages = p
	fixture.server.pluginAdministration = &fixturePluginAdministration{status: plugins.PluginStatus{PluginID: "teamup.example-bridge", Enabled: false, ManagedAdapters: []plugins.ManagedAdapter{}}}
	r := fixture.request(http.MethodGet, "/v1/plugins", "", operator, nil)
	if r.Code != 200 || !bytes.Contains(r.Body.Bytes(), []byte(`"plugins":[]`)) {
		t.Fatalf("removed tombstone visible %s", r.Body.String())
	}
	_, finish, failure := p.begin("teamup.webui", "inflight", "body")
	if failure != nil {
		t.Fatal(failure)
	}
	defer finish()
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.session-manager","version":"1.2.3","idempotency_key":"second"}`},
		{http.MethodPost, "/v1/plugins/teamup.webui:remove", `{"idempotency_key":"remove"}`},
		{http.MethodPut, "/v1/plugins/teamup.webui/enablement", `{"expected_revision":0}`},
		{http.MethodPost, "/v1/plugins/teamup.webui:disable", ""},
		{http.MethodPost, "/v1/plugins/teamup.webui:restart", ""},
	} {
		r := fixture.request(tc.method, tc.path, tc.body, operator, nil)
		if r.Code != 409 || !bytes.Contains(r.Body.Bytes(), []byte(`"code":"plugin_operation_running"`)) {
			t.Fatalf("busy %s %d %s", tc.path, r.Code, r.Body.String())
		}
	}
}

func TestPluginpageWireConformance(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"list", http.MethodGet, "/v1/plugin-releases", "", 200},
		{"install", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"c1"}`, 200},
		{"remove", http.MethodPost, "/v1/plugins/teamup.webui:remove", `{"idempotency_key":"c1"}`, 200},
		{"invalid", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"c1","extra":true}`, 400},
		{"missing release", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"9.9.9","idempotency_key":"c1"}`, 404},
		{"checksum", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"c1"}`, 502},
		{"download", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"c1"}`, 502},
		{"protocol", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"c1"}`, 422},
		{"mismatch", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"c1"}`, 422},
		{"unreachable", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"c1"}`, 502},
		{"missing plugin", http.MethodPost, "/v1/plugins/teamup.webui:remove", `{"idempotency_key":"c1"}`, 404},
		{"stop failed", http.MethodPost, "/v1/plugins/teamup.webui:remove", `{"idempotency_key":"c1"}`, 502},
		{"busy install", http.MethodPost, "/v1/plugin-releases:install", `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"c1"}`, 409},
		{"busy remove", http.MethodPost, "/v1/plugins/teamup.webui:remove", `{"idempotency_key":"c1"}`, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
			operator, _ := bootstrapOperator(t, f, false)
			p, a := packageProject(t)
			f.server.pluginPackages = p
			f.server.pluginAdministration = a
			id, version, kind, protocol := "teamup.webui", "1.2.3", "client", plugins.PluginProtocolVersion
			if tc.name == "protocol" {
				protocol = 999
			}
			if tc.name == "mismatch" {
				version = "2.0.0"
			}
			releaseSource(t, p, id, pluginArchive(t, id, version, kind, protocol), tc.name == "checksum", tc.name == "download")
			if tc.name == "unreachable" {
				source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
				defer source.Close()
				p.apiBase = source.URL
				p.client = source.Client()
			}
			if tc.name == "remove" || tc.name == "stop failed" {
				installPrior(t, p, id, "client")
			}
			if tc.name == "stop failed" {
				a.enabled = true
				a.stopFailure = true
			}
			if strings.HasPrefix(tc.name, "busy ") {
				_, finish, failure := p.begin(id, "busy", "busy")
				if failure != nil {
					t.Fatal(failure)
				}
				defer finish()
			}
			response := f.request(tc.method, tc.path, tc.body, operator, nil)
			if response.Code != tc.want {
				t.Fatalf("%d %s", response.Code, response.Body.String())
			}
			recordPluginWire(t, tc.name, tc.method, tc.path, tc.body, response)
			if tc.name == "list" || tc.name == "install" || tc.name == "remove" {
				r := f.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"c1-agent","display_name":"Agent"}`)
				var agent struct {
					Handle string `json:"session_handle"`
				}
				decodeResponse(t, r, &agent)
				denied := f.request(tc.method, tc.path, tc.body, agent.Handle, nil)
				if denied.Code != 403 {
					t.Fatalf("member %d %s", denied.Code, denied.Body.String())
				}
				recordPluginWire(t, "member-"+tc.name, tc.method, tc.path, tc.body, denied)
			}
		})
	}
}
func recordPluginWire(t *testing.T, name, method, path, request string, response *httptest.ResponseRecorder) {
	t.Helper()
	dir := os.Getenv("TEAMUP_PLUGINPAGE_WIRE_EVIDENCE")
	if dir == "" {
		return
	}
	var body any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"name": name, "method": method, "path": path, "request": request, "status": response.Code, "response": body})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPluginPackageInstallSurvivesCancelledAnswer(t *testing.T) {
	f := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, f, false)
	p, a := packageProject(t)
	f.server.pluginPackages = p
	f.server.pluginAdministration = a
	releaseSource(t, p, "teamup.webui", pluginArchive(t, "teamup.webui", "1.2.3", "client", plugins.PluginProtocolVersion), false, false)
	underlying := p.client.Transport
	started, proceed := make(chan struct{}), make(chan struct{})
	p.client.Transport = packageRoundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, ".tar.gz") {
			close(started)
			<-proceed
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
		}
		return underlying.RoundTrip(r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := `{"plugin_id":"teamup.webui","version":"1.2.3","idempotency_key":"lost-answer"}`
	request := httptest.NewRequest(http.MethodPost, "/v1/plugin-releases:install", strings.NewReader(body)).WithContext(ctx)
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+operator)
	request.Header.Set("Content-Type", "application/json")
	answer := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); f.handler.ServeHTTP(answer, request) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(proceed)
		t.Fatal("download not reached")
	}
	cancel()
	close(proceed)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("install did not finish")
	}
	if answer.Code != 200 {
		t.Fatalf("cancelled answer %d %s", answer.Code, answer.Body.String())
	}
	retry := f.request(http.MethodPost, "/v1/plugin-releases:install", body, operator, nil)
	if retry.Code != 200 || retry.Body.String() != answer.Body.String() {
		t.Fatalf("retry %d %s", retry.Code, retry.Body.String())
	}
	doc, err := toolchain.Read(p.root)
	if err != nil || doc.Plugins["teamup.webui"].Revision != 1 {
		t.Fatalf("selection revision %+v %v", doc, err)
	}
}

type packageRoundTrip func(*http.Request) (*http.Response, error)

func (f packageRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// This exercises the new room-lifetime shared state without database-fixture
// migrations, which are unrelated to the package-operation admission risk.
func TestPluginPackageConcurrentAdmissionAndReplay(t *testing.T) {
	p, _ := packageProject(t)
	_, finish, failure := p.begin("teamup.webui", "first", "install:first")
	if failure != nil {
		t.Fatal(failure)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, _, failure := p.begin("teamup.example-bridge", fmt.Sprint(i), "other"); failure == nil || failure.Code != "plugin_operation_running" {
				t.Errorf("concurrent operation %+v", failure)
			}
			if _, failure := p.beginControl("teamup.webui"); failure == nil || failure.Code != "plugin_operation_running" {
				t.Errorf("concurrent control %+v", failure)
			}
		}(i)
	}
	wg.Wait()
	p.remember("first", "install:first", map[string]string{"plugin_id": "teamup.webui"}, nil)
	finish()
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answer, finish, failure := p.begin("teamup.webui", "first", "install:first")
			if failure != nil || answer == nil || finish != nil {
				t.Errorf("concurrent replay %+v %+v", answer, failure)
			}
			if _, _, failure := p.begin("teamup.webui", "first", "remove:first"); failure == nil || failure.Code != "invalid_request" {
				t.Errorf("crossed replay %+v", failure)
			}
		}()
	}
	wg.Wait()
}
func TestPluginPackageConcurrentReleaseCache(t *testing.T) {
	p, _ := packageProject(t)
	count := releaseSource(t, p, "teamup.webui", nil, false, false)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, failure := p.releases(context.Background()); failure != nil {
				t.Error(failure)
			}
		}()
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatalf("source requests %d, want cached one", count.Load())
	}
}

func TestNoProtectReleaseShape(t *testing.T) {
	p, _ := packageProject(t)
	releaseSource(t, p, "teamup.webui", nil, false, false)
	value, failure := p.releases(context.Background())
	if failure != nil {
		t.Fatal(failure)
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 || fields["releases_state"] == nil || fields["plugins"] == nil {
		t.Fatalf("release fields: %s", data)
	}
}

func TestPluginReleasesFollowTheRunningCoreAfterThePinMoves(t *testing.T) {
	p, _ := packageProject(t)
	const next = "2.0.0"
	if err := toolchain.Update(p.root, func(d *toolchain.Document) error {
		d.Core.Version = next
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const id = "teamup.webui"
	releaseSource(t, p, id, pluginArchive(t, id, p.coreVersion, "client", plugins.PluginProtocolVersion), false, false)
	result, failure := p.releases(t.Context())
	if failure != nil {
		t.Fatal(failure)
	}
	catalog := result.(packageacquire.PluginCatalog)
	if len(catalog.Plugins) != 1 || catalog.Plugins[0].NewestVersion != p.coreVersion || !slices.Equal(catalog.Plugins[0].Versions, []string{p.coreVersion}) {
		t.Fatalf("catalog for running core = %+v", catalog)
	}
	body := installBody(id)
	body.Version = next
	if _, failure := p.install(t.Context(), session.Session{}, body); failure == nil || failure.Code != "release_not_found" {
		t.Fatalf("install for the next-start core returned %+v", failure)
	}
	if _, failure := p.install(t.Context(), session.Session{}, installBody(id)); failure != nil {
		t.Fatal(failure)
	}
	doc, err := toolchain.Read(p.root)
	if err != nil || doc.Plugins[id].Version != p.coreVersion {
		t.Fatalf("selected plugin = %+v, %v", doc.Plugins[id], err)
	}

	pin, err := os.ReadFile(toolchain.Path(p.root))
	if err != nil {
		t.Fatal(err)
	}
	pin = bytes.Replace(pin, []byte("{"), []byte(`{"channel":"dev",`), 1)
	if err := os.WriteFile(toolchain.Path(p.root), pin, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, failure := p.releases(t.Context()); failure == nil || !strings.Contains(failure.Message, "channel") {
		t.Fatalf("catalog accepted a removed field: %+v", failure)
	}
}

package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

func sourceUpload(t *testing.T, f *apiFixture, token, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	part, err := m.CreateFormFile("package", filename)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(data)
	m.Close()
	r := httptest.NewRequest("POST", "/v1/plugin-packages", &b)
	r.Header.Set("Content-Type", m.FormDataContentType())
	r.Header.Set("Authorization", session.AuthorizationScheme+" "+token)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func TestPluginSourceUploadInstallReplay(t *testing.T) {
	f := newAPIFixture(t, nil)
	token, _ := bootstrapOperator(t, f, false)
	p, a := packageProject(t)
	f.server.pluginPackages = p
	f.server.pluginAdministration = a
	data := pluginArchive(t, "fixture.source", "1.2.3", "service", plugins.PluginProtocolVersion)
	staged := sourceUpload(t, f, token, "plugin.tgz", data)
	if staged.Code != 201 {
		t.Fatalf("stage: %d %s", staged.Code, staged.Body)
	}
	var pkg struct {
		ID string `json:"package_id"`
	}
	json.Unmarshal(staged.Body.Bytes(), &pkg)
	route := "/v1/plugin-packages/" + pkg.ID + ":install"
	body := `{"idempotency_key":"source-key"}`
	first := f.request(http.MethodPost, route, body, token, nil)
	if first.Code != 200 {
		t.Fatalf("install: %d %s", first.Code, first.Body)
	}
	replay := f.request(http.MethodPost, route, body, token, nil)
	if replay.Code != 200 || replay.Body.String() != first.Body.String() || a.starts != 1 {
		t.Fatalf("replay: %d %s starts=%d", replay.Code, replay.Body, a.starts)
	}
}

// A stage request goes through exactly the same streaming decoder as HTTP, with
// a real project and the existing publisher/registry rather than mocked files.
func stageFile(t *testing.T, p *PluginPackages, name string, data []byte) (*stagedPluginPackage, *apiError) {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	part, err := m.CreateFormFile("package", name)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(data)
	m.Close()
	r := httptest.NewRequest("POST", "/v1/plugin-packages", &b)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return p.stage(httptest.NewRecorder(), r)
}
func stageURL(t *testing.T, p *PluginPackages, url string) (*stagedPluginPackage, *apiError) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"url": url})
	r := httptest.NewRequest("POST", "/v1/plugin-packages", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return p.stage(httptest.NewRecorder(), r)
}
func wantSourceFailure(t *testing.T, f *apiError, status int, code string) {
	t.Helper()
	if f == nil || f.Status != status || f.Code != code {
		t.Fatalf("failure %+v; want %d %s", f, status, code)
	}
}

func TestPluginSourceKindsAndVersions(t *testing.T) {
	for _, tc := range []struct {
		name, id, kind, version string
		prior, on               bool
	}{
		{"service", "fixture.source", "service", "1.2.3", false, false},
		{"connector", "fixture.connector", "connector", "1.2.3", false, false},
		{"webui", "teamup.webui", "client", "1.2.3", false, false},
		{"newer on", "fixture.source", "service", "2.0.0", true, true},
		{"equal off", "fixture.source", "service", "1.0.0", true, false},
		{"older on", "fixture.source", "service", "0.9.0", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a := packageProject(t)
			if tc.prior {
				installPrior(t, p, tc.id, tc.kind)
			}
			a.enabled = tc.on
			data := pluginArchive(t, tc.id, tc.version, tc.kind, plugins.PluginProtocolVersion)
			staged, f := stageFile(t, p, "the-plugin.tgz", data)
			if f != nil {
				t.Fatal(f)
			}
			sum := sha256.Sum256(data)
			if staged.PluginID != tc.id || staged.DisplayName != "Fixture" || staged.Version != tc.version || string(staged.Kind) != tc.kind || staged.SHA256 != hex.EncodeToString(sum[:]) || staged.ServedBy != nil || staged.Source.Kind != "upload" || staged.Source.Reference != "the-plugin.tgz" {
				t.Fatalf("description %+v", staged)
			}
			if tc.prior {
				if staged.InstalledVersion == nil || *staged.InstalledVersion != "1.0.0" {
					t.Fatal(staged)
				}
			} else if staged.InstalledVersion != nil {
				t.Fatal(staged)
			}
			before, err := toolchain.Read(p.root)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.prior && len(before.Plugins) != 0 {
				t.Fatal("staging selected plugin")
			}
			value, f := p.installStaged(context.Background(), session.Session{}, staged.ID)
			if f != nil {
				t.Fatal(f)
			}
			answer := value.(pluginInstallAnswer)
			expected := "installed_and_started"
			if tc.kind == "client" {
				expected = "installed_run_in_terminal"
			} else if tc.prior {
				expected = "updated_stays_off"
				if tc.on {
					expected = "updated_and_restarted"
				}
			}
			if answer.Outcome != expected {
				t.Fatalf("outcome %+v", answer)
			}
			doc, err := toolchain.Read(p.root)
			if err != nil {
				t.Fatal(err)
			}
			got := doc.Plugins[tc.id]
			if got.Version != tc.version || got.Source != "upload" || got.SourceRef != "the-plugin.tgz" || got.ArchiveSHA256 != staged.SHA256 || got.Origin.Commit != nil || got.Origin.Dirty != nil {
				t.Fatalf("selection %+v", got)
			}
			entries, err := os.ReadDir(p.stageDir())
			if err != nil || len(entries) != 0 {
				t.Fatalf("staging left %+v %v", entries, err)
			}
		})
	}
}

func TestPluginSourceAddressRulesAndDownloads(t *testing.T) {
	p, _ := packageProject(t)
	for _, url := range []string{"http://example.test/a", "https://user@example.test/a", "https://example.test/a?q=1", "https://example.test/a?", "https://example.test/a#frag", "https://example.test/a#", "https:///a", "https://example.test/" + strings.Repeat("x", 2028)} {
		_, f := stageURL(t, p, url)
		wantSourceFailure(t, f, 422, "package_url_invalid")
	}
	data := pluginArchive(t, "fixture.source", "1.2.3", "service", plugins.PluginProtocolVersion)
	second := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data) }))
	defer second.Close()
	var first *httptest.Server
	first = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/404":
			http.NotFound(w, r)
		case "/redirect":
			http.Redirect(w, r, second.URL+"/package", 302)
		case "/six":
			http.Redirect(w, r, "/five", 302)
		case "/five":
			http.Redirect(w, r, "/four", 302)
		case "/four":
			http.Redirect(w, r, "/three", 302)
		case "/three":
			http.Redirect(w, r, "/two", 302)
		case "/two":
			http.Redirect(w, r, "/one", 302)
		case "/one":
			http.Redirect(w, r, "/ok", 302)
		case "/large":
			w.Header().Set("Content-Length", fmt.Sprint(packageByteLimit+1))
		case "/large-stream":
			w.(http.Flusher).Flush()
			io.CopyN(w, zeroPackageReader{}, packageByteLimit+1)
		default:
			w.Write(data)
		}
	}))
	defer first.Close()
	p.client = first.Client()
	for _, path := range []string{"/ok", "/redirect", "/five"} {
		url := strings.Replace(first.URL, "https:", "HTTPS:", 1) + path
		value, f := stageURL(t, p, url)
		if f != nil {
			t.Fatal(f)
		}
		host := strings.TrimPrefix(first.URL, "https://")
		if path == "/redirect" {
			host = strings.TrimPrefix(second.URL, "https://")
		}
		if value.ServedBy == nil || *value.ServedBy != host || value.Source.Reference != url || value.Source.Kind != "url" {
			t.Fatalf("description %+v host %s", value, host)
		}
		if path == "/redirect" {
			if _, f = p.installStaged(context.Background(), session.Session{}, value.ID); f != nil {
				t.Fatal(f)
			}
			doc, _ := toolchain.Read(p.root)
			if doc.Plugins["fixture.source"].SourceRef != url || doc.Plugins["fixture.source"].Source != "url" {
				t.Fatal(doc)
			}
		}
	}
	for _, tc := range []struct {
		path, code string
		status     int
	}{{"/404", "package_download_failed", 502}, {"/six", "package_download_failed", 502}, {"/large", "package_too_large", 413}, {"/large-stream", "package_download_failed", 502}} {
		t.Run(tc.path, func(t *testing.T) {
			_, f := stageURL(t, p, first.URL+tc.path)
			wantSourceFailure(t, f, tc.status, tc.code)
		})
	}
	p.client = &http.Client{Timeout: time.Millisecond, Transport: packageRoundTrip(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })}
	_, f := stageURL(t, p, first.URL+"/ok")
	wantSourceFailure(t, f, 502, "package_download_failed")
}

type zeroPackageReader struct{}

func (zeroPackageReader) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestPluginSourceInvalidPackagesAndFilenames(t *testing.T) {
	for _, name := range []string{"", "../package.tgz", "a/b.tgz", `a\b.tgz`, strings.Repeat("a", 256), "a\x7fb.tgz", "a\x01b.tgz", "a\xffb.tgz"} {
		t.Run(fmt.Sprintf("name-%q", name), func(t *testing.T) {
			p, _ := packageProject(t)
			_, f := stageFile(t, p, name, []byte("invalid"))
			wantSourceFailure(t, f, 400, "invalid_request")
		})
	}
	for _, tc := range []struct {
		name, id, kind string
		protocol       int
		code           string
	}{
		{"broken", "fixture.source", "service", plugins.PluginProtocolVersion, "package_invalid"},
		{"core", "fixture.source", "service", plugins.PluginProtocolVersion, "package_invalid"},
		{"entries", "fixture.source", "service", plugins.PluginProtocolVersion, "package_invalid"},
		{"unpacked", "fixture.source", "service", plugins.PluginProtocolVersion, "package_invalid"},
		{"manifest", "fixture.source", "service", plugins.PluginProtocolVersion, "package_invalid"},
		{"protocol", "fixture.source", "service", 999, "plugin_incompatible"},
		{"other client", "fixture.client", "client", plugins.PluginProtocolVersion, "package_unsupported"},
		{"changed kind", "teamup.webui", "service", plugins.PluginProtocolVersion, "package_kind_changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := packageProject(t)
			if tc.name == "changed kind" {
				installPrior(t, p, tc.id, "client")
			}
			data := pluginArchive(t, tc.id, "1.2.3", tc.kind, tc.protocol)
			switch tc.name {
			case "broken":
				data = []byte("broken archive")
			case "core":
				data = sourceTar(t, []sourceTarEntry{{"teamup-core", "binary", 6}})
			case "entries":
				var files []sourceTarEntry
				for i := 0; i < 257; i++ {
					files = append(files, sourceTarEntry{fmt.Sprintf("bundle/%d", i), "", 0})
				}
				data = sourceTar(t, files)
			case "unpacked":
				data = sourceTar(t, []sourceTarEntry{{"bundle/manifest.json", "{}", packageByteLimit + 1}})
			case "manifest":
				data = sourceTar(t, []sourceTarEntry{{"bundle/manifest.json", "{}", 2}})
			}
			_, f := stageFile(t, p, "package.tgz", data)
			wantSourceFailure(t, f, 422, tc.code)
			entries, _ := os.ReadDir(p.stageDir())
			if len(entries) != 0 {
				t.Fatal("failure left staging", entries)
			}
		})
	}
}

type sourceTarEntry struct {
	name, text string
	size       int64
}

func sourceTar(t *testing.T, entries []sourceTarEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0600, Size: e.size}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(e.text))
		if e.size > int64(len(e.text)) {
			break
		}
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}

func TestPluginSourceStageLifetimeConcurrencyAndLocks(t *testing.T) {
	p, _ := packageProject(t)
	data := pluginArchive(t, "fixture.source", "1.2.3", "service", plugins.PluginProtocolVersion)
	first, f := stageFile(t, p, "one.tgz", data)
	if f != nil {
		t.Fatal(f)
	}
	second, f := stageFile(t, p, "two.tgz", data)
	if f != nil {
		t.Fatal(f)
	}
	if _, err := os.Stat(first.path); !os.IsNotExist(err) {
		t.Fatal("old package retained", err)
	}
	if _, f = p.installStaged(context.Background(), session.Session{}, first.ID); f == nil || f.Code != "package_not_found" {
		t.Fatal(f)
	}
	entries, _ := os.ReadDir(p.stageDir())
	if len(entries) != 1 {
		t.Fatal(entries)
	}
	if err := os.WriteFile(second.path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	_, f = p.installStaged(context.Background(), session.Session{}, second.ID)
	wantSourceFailure(t, f, 404, "package_not_found")
	p.discard(second.ID)
	p.discard(second.ID)
	entries, _ = os.ReadDir(p.stageDir())
	if len(entries) != 0 {
		t.Fatal(entries)
	}
	started, proceed := make(chan struct{}), make(chan struct{})
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-proceed; w.Write(data) }))
	defer source.Close()
	p.client = source.Client()
	done := make(chan *apiError, 1)
	go func() { _, f := stageURL(t, p, source.URL+"/package"); done <- f }()
	<-started
	_, f = stageFile(t, p, "racing.tgz", data)
	wantSourceFailure(t, f, 409, "package_check_running")
	// Staging doesn't take the two launcher's operation locks.
	release, f := p.locks()
	if f != nil {
		t.Fatal(f)
	}
	release()
	close(proceed)
	if f := <-done; f != nil {
		t.Fatal(f)
	}
	// Staging also remains possible while a change holds those locks.
	release, f = p.locks()
	if f != nil {
		t.Fatal(f)
	}
	staged, f := stageFile(t, p, "after.tgz", data)
	if f != nil {
		release()
		t.Fatal(f)
	}
	_, f = p.installStaged(context.Background(), session.Session{}, staged.ID)
	wantSourceFailure(t, f, 409, "plugin_operation_running")
	release()
	if _, f = p.installStaged(context.Background(), session.Session{}, staged.ID); f != nil {
		t.Fatal(f)
	}
}

func TestPluginSourceRoomStartStopAndCA(t *testing.T) {
	p, _ := packageProject(t)
	data := pluginArchive(t, "fixture.source", "1.2.3", "service", plugins.PluginProtocolVersion)
	staged, f := stageFile(t, p, "before.tgz", data)
	if f != nil {
		t.Fatal(f)
	}
	restarted := NewPluginPackages(p.root, p.coreVersion, p.admin, p.registry)
	if err := restarted.Start(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(p.stageDir())
	if len(entries) != 0 {
		t.Fatal(entries)
	}
	_, f = restarted.installStaged(context.Background(), session.Session{}, staged.ID)
	wantSourceFailure(t, f, 404, "package_not_found")
	if info, err := os.Stat(p.stageDir()); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal(info, err)
	}
	t.Setenv("TEAMUP_ENABLE_TEST_COMMANDS", "")
	t.Setenv("TEAMUP_TEST_PACKAGE_CA", "/missing/ca")
	if err := restarted.Start(); err != nil {
		t.Fatalf("test CA active without opt-in: %v", err)
	}
	t.Setenv("TEAMUP_ENABLE_TEST_COMMANDS", "1")
	if err := restarted.Start(); err == nil || !strings.Contains(err.Error(), "TEAMUP_TEST_PACKAGE_CA:") {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, []byte("not PEM"), 0600)
	t.Setenv("TEAMUP_TEST_PACKAGE_CA", ca)
	if err := restarted.Start(); err == nil || !strings.Contains(err.Error(), "TEAMUP_TEST_PACKAGE_CA:") {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data) }))
	defer server.Close()
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	os.WriteFile(ca, pemBytes, 0600)
	if err := restarted.Start(); err != nil {
		t.Fatal(err)
	}
	if _, f = stageURL(t, restarted, server.URL+"/package"); f != nil {
		t.Fatal(f)
	}
	if err := restarted.Close(); err != nil {
		t.Fatal(err)
	}
	entries, _ = os.ReadDir(p.stageDir())
	if len(entries) != 0 {
		t.Fatal(entries)
	}
}

func TestPluginSourceUploadBoundsTruncationAndStall(t *testing.T) {
	p, _ := packageProject(t)
	// Stream 129 MiB without materializing it in memory.
	var header bytes.Buffer
	m := multipart.NewWriter(&header)
	part, err := m.CreateFormFile("package", "large.tgz")
	if err != nil {
		t.Fatal(err)
	}
	_ = part
	r := httptest.NewRequest("POST", "/v1/plugin-packages", io.MultiReader(bytes.NewReader(header.Bytes()), io.LimitReader(zeroPackageReader{}, 129<<20)))
	r.Header.Set("Content-Type", m.FormDataContentType())
	_, f := p.stage(httptest.NewRecorder(), r)
	wantSourceFailure(t, f, 413, "package_too_large")
	var b bytes.Buffer
	m = multipart.NewWriter(&b)
	part, _ = m.CreateFormFile("package", "cutoff.tgz")
	part.Write([]byte("partial"))
	r = httptest.NewRequest("POST", "/v1/plugin-packages", &b)
	r.Header.Set("Content-Type", m.FormDataContentType())
	_, f = p.stage(httptest.NewRecorder(), r)
	wantSourceFailure(t, f, 400, "package_upload_failed")
	// The injected clock advances the read deadline to the past, exercising a
	// real stalled network body without spending 30 seconds in the test.
	p.now = func() time.Time { return time.Now().Add(-31 * time.Second) }
	result := make(chan *apiError, 1)
	room := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, f := p.stage(w, r); result <- f; w.WriteHeader(400) }))
	defer room.Close()
	rd, wr := io.Pipe()
	defer rd.Close()
	defer wr.Close()
	req, _ := http.NewRequest("POST", room.URL, rd)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=stall")
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
	}()
	wr.Write([]byte("--stall\r\nContent-Disposition: form-data; name=\"package\"; filename=\"stall.tgz\"\r\n\r\n"))
	select {
	case f := <-result:
		wantSourceFailure(t, f, 400, "package_upload_failed")
	case <-time.After(5 * time.Second):
		t.Fatal("stall deadline did not fire")
	}
	wr.Close()
	<-done
}

func TestPluginSourceWireErrorsReplayAndAccess(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	token, _ := bootstrapOperator(t, f, false)
	p, a := packageProject(t)
	f.server.pluginPackages = p
	f.server.pluginAdministration = a
	data := pluginArchive(t, "fixture.source", "1.2.3", "service", plugins.PluginProtocolVersion)
	first := sourceUpload(t, f, token, "one.tgz", data)
	if first.Code != 201 {
		t.Fatal(first.Body)
	}
	var pkg stagedPluginPackage
	if err := json.Unmarshal(first.Body.Bytes(), &pkg); err != nil {
		t.Fatal(err)
	}
	body := `{"idempotency_key":"source-key"}`
	route := "/v1/plugin-packages/" + pkg.ID + ":install"
	installed := f.request("POST", route, body, token, nil)
	if installed.Code != 200 {
		t.Fatal(installed.Body)
	}
	// Discarding consumed state doesn't affect idempotency answers.
	for i := 0; i < 2; i++ {
		r := f.request("DELETE", "/v1/plugin-packages/"+pkg.ID, "", token, nil)
		if r.Code != 204 {
			t.Fatal(r.Code, r.Body)
		}
	}
	replay := f.request("POST", route, body, token, nil)
	if replay.Code != 200 || replay.Body.String() != installed.Body.String() || a.starts != 1 {
		t.Fatal(replay.Body)
	}
	other := f.request("POST", "/v1/plugin-packages/pkg_00000000000000000000000000:install", body, token, nil)
	if other.Code != 400 {
		t.Fatal(other.Code, other.Body)
	}
	_, finish, failure := p.begin("fixture.source", "busy", "other")
	if failure != nil {
		t.Fatal(failure)
	}
	busy := f.request("POST", route, `{"idempotency_key":"other-key"}`, token, nil)
	finish()
	if busy.Code != 409 {
		t.Fatal(busy.Body)
	}
	agentResponse := f.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"source-agent","display_name":"Agent"}`)
	var agent struct {
		Handle string `json:"session_handle"`
	}
	decodeResponse(t, agentResponse, &agent)
	for _, tc := range []struct{ method, path, body string }{{"POST", "/v1/plugin-packages", `{"url":"https://example.test/a"}`}, {"POST", route, body}, {"DELETE", "/v1/plugin-packages/" + pkg.ID, ""}} {
		denied := f.request(tc.method, tc.path, tc.body, agent.Handle, nil)
		if denied.Code != 403 {
			t.Fatal(denied.Code, denied.Body)
		}
	}
}

func TestPluginSourceDiagnostics(t *testing.T) {
	f := newAPIFixture(t, nil)
	token, _ := bootstrapOperator(t, f, false)
	p, a := packageProject(t)
	f.server.pluginPackages = p
	f.server.pluginAdministration = a
	var output bytes.Buffer
	prior := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(prior)
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(418) }))
	defer source.Close()
	p.client = source.Client()
	body, _ := json.Marshal(map[string]string{"url": source.URL + "/private-cause"})
	r := f.request("POST", "/v1/plugin-packages", string(body), token, nil)
	if r.Code != 502 || strings.Contains(r.Body.String(), "418") || strings.Count(output.String(), "package_download_failed") != 1 || !strings.Contains(output.String(), "HTTP 418") {
		t.Fatalf("response %d %s log=%s", r.Code, r.Body, output.String())
	}
	output.Reset()
	r = f.request("POST", "/v1/plugin-packages", `{"url":"https://example.test/","private":"cause"}`, token, nil)
	if r.Code != 400 || strings.Contains(r.Body.String(), "private") || strings.Count(output.String(), "invalid_request") != 1 || !strings.Contains(output.String(), "private") {
		t.Fatalf("response %d %s log=%s", r.Code, r.Body, output.String())
	}
	output.Reset()
	r = f.request("POST", "/v1/plugin-packages", `{}`, "", nil)
	if r.Code != 401 || strings.Count(output.String(), "unauthenticated") != 1 {
		t.Fatalf("response %d %s log=%s", r.Code, r.Body, output.String())
	}
}

func TestPluginSourceWireConformance(t *testing.T) {
	f := newAPIFixture(t, nil)
	token, _ := bootstrapOperator(t, f, false)
	p, a := packageProject(t)
	f.server.pluginPackages = p
	f.server.pluginAdministration = a
	data := pluginArchive(t, "fixture.source", "1.2.3", "service", plugins.PluginProtocolVersion)
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data) }))
	defer source.Close()
	p.client = source.Client()
	body, _ := json.Marshal(map[string]string{"url": source.URL + "/package"})
	assertContractSchema(t, "/components/schemas/StagePluginPackageURL", body)
	staged := f.request("POST", "/v1/plugin-packages", string(body), token, nil)
	if staged.Code != 201 {
		t.Fatal(staged.Code, staged.Body)
	}
	assertContractSchema(t, "/components/schemas/StagedPluginPackage", staged.Body.Bytes())
	var pkg stagedPluginPackage
	json.Unmarshal(staged.Body.Bytes(), &pkg)
	body = []byte(`{"idempotency_key":"wire-source"}`)
	assertContractSchema(t, "/components/schemas/InstallStagedPluginPackage", body)
	response := f.request("POST", "/v1/plugin-packages/"+pkg.ID+":install", string(body), token, nil)
	if response.Code != 200 {
		t.Fatal(response.Code, response.Body)
	}
	assertContractSchema(t, "/components/schemas/PluginPackageInstallResponse", response.Body.Bytes())
	upload := sourceUpload(t, f, token, "by-file.tgz", data)
	if upload.Code != 201 {
		t.Fatal(upload.Code, upload.Body)
	}
	assertContractSchema(t, "/components/schemas/StagedPluginPackage", upload.Body.Bytes())
	json.Unmarshal(upload.Body.Bytes(), &pkg)
	deleted := f.request("DELETE", "/v1/plugin-packages/"+pkg.ID, "", token, nil)
	if deleted.Code != 204 || deleted.Body.Len() != 0 {
		t.Fatal(deleted.Code, deleted.Body)
	}
	for _, tc := range []struct {
		path, body string
		status     int
	}{{"/v1/plugin-packages", `{}`, 400}, {"/v1/plugin-packages", `{"url":"http://invalid.test"}`, 422}, {"/v1/plugin-packages/" + pkg.ID + ":install", `{"idempotency_key":"missing"}`, 404}} {
		response := f.request("POST", tc.path, tc.body, token, nil)
		if response.Code != tc.status {
			t.Fatal(response.Code, response.Body)
		}
		assertContractSchema(t, "/components/schemas/ErrorBody", response.Body.Bytes())
	}
}

func TestPluginSourceInstallRevalidatesKindAndIdentity(t *testing.T) {
	for _, changed := range []string{"kind", "identity"} {
		t.Run(changed, func(t *testing.T) {
			p, _ := packageProject(t)
			data := pluginArchive(t, "teamup.webui", "1.2.3", "client", plugins.PluginProtocolVersion)
			staged, f := stageFile(t, p, "webui.tgz", data)
			if f != nil {
				t.Fatal(f)
			}
			if changed == "kind" {
				installPrior(t, p, "teamup.webui", "service")
			} else {
				p.staged.Version = "other-version"
			}
			_, f = p.installStaged(context.Background(), session.Session{}, staged.ID)
			want := "plugin_incompatible"
			if changed == "kind" {
				want = "package_kind_changed"
			}
			wantSourceFailure(t, f, 422, want)
		})
	}
}

func TestPluginSourceMultipartShape(t *testing.T) {
	for _, tc := range []string{"missing", "two", "wrong-field", "truncated-second"} {
		t.Run(tc, func(t *testing.T) {
			p, _ := packageProject(t)
			var b bytes.Buffer
			m := multipart.NewWriter(&b)
			name := "package"
			if tc == "wrong-field" {
				name = "file"
			}
			if tc != "missing" {
				part, _ := m.CreateFormFile(name, "a.tgz")
				part.Write([]byte("archive"))
			}
			if tc == "two" {
				part, _ := m.CreateFormFile("package", "b.tgz")
				part.Write([]byte("archive"))
			}
			if tc == "truncated-second" {
				m.CreateFormFile("package", "b.tgz")
			} else {
				m.Close()
			}
			r := httptest.NewRequest("POST", "/v1/plugin-packages", &b)
			r.Header.Set("Content-Type", m.FormDataContentType())
			_, f := p.stage(httptest.NewRecorder(), r)
			want := "invalid_request"
			if tc == "truncated-second" {
				want = "invalid_request"
			} // A second part is already an invalid shape before its body is read.
			wantSourceFailure(t, f, 400, want)
		})
	}
}

package webui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const testTabID = "0123456789abcdef0123456789abcdef"
const testLoadID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestIPv6WildcardOverrideOnlyBindsIPv6(t *testing.T) {
	for _, address := range []string{"[0:0:0:0:0:0:0:0]:0", "[::%lo]:0"} {
		t.Run(address, func(t *testing.T) {
			probe, err := net.Listen("tcp6", address)
			if err != nil {
				t.Skipf("IPv6 listening on %s unavailable: %v", address, err)
			}
			_ = probe.Close()

			instance := launcher{options: Options{Listen: address}}
			listener, err := instance.bind()
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			port := listener.Addr().(*net.TCPAddr).Port
			ipv4, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				t.Fatalf("IPv6 wildcard claimed the IPv4 port: %v", err)
			}
			_ = ipv4.Close()
		})
	}
}

func testBrowserContext() context.Context {
	return withBrowserConnection(context.Background(), testClientID, testTabID, testLoadID)
}
func addTestBrowserIdentity(request *http.Request) {
	q := request.URL.Query()
	if !q.Has("tab") {
		q.Set("tab", testTabID)
	}
	if !q.Has("load") {
		q.Set("load", testLoadID)
	}
	request.URL.RawQuery = q.Encode()
}

const testCoreHandle = "core-handle-must-never-reach-browser"

type coreFixture struct {
	socketPath string
	server     *http.Server
	listener   net.Listener

	bootstraps              atomic.Int32
	heartbeats              atomic.Int32
	closes                  atomic.Int32
	activities              atomic.Int32
	messages                atomic.Int32
	streams                 atomic.Int32
	rejectAuth              atomic.Bool
	roomProtocol            atomic.Value // optional JSON fragment such as `"connector_protocol":0,` for the bootstrap response
	dropNextMessageResponse atomic.Bool
	messageMu               sync.Mutex
	messageBodies           map[string]string
	intentMu                sync.Mutex
	intents                 []string // "METHOD path intent", in arrival order
	searches                []string // q values of GET /v1/messages, guarded by intentMu
	reactions               []string // "METHOD path?query key body" of reaction routes, guarded by intentMu
}

func (fixture *coreFixture) recordedIntents() []string {
	fixture.intentMu.Lock()
	defer fixture.intentMu.Unlock()
	return append([]string(nil), fixture.intents...)
}

func newCoreFixture(t *testing.T) *coreFixture {
	t.Helper()
	listener, err := listenTestCore(testCoreSocketPath(t))
	if err != nil {
		t.Fatal(err)
	}
	fixture := &coreFixture{socketPath: listener.Addr().String(), listener: listener, messageBodies: make(map[string]string)}
	fixture.server = &http.Server{Handler: http.HandlerFunc(fixture.handle)}
	go func() { _ = fixture.server.Serve(listener) }()
	t.Cleanup(func() {
		_ = fixture.server.Close()
		_ = listener.Close()
	})
	return fixture
}

func (fixture *coreFixture) handle(writer http.ResponseWriter, request *http.Request) {
	fixture.intentMu.Lock()
	fixture.intents = append(fixture.intents, request.Method+" "+request.URL.Path+" "+strings.Join(request.Header.Values(intentHeader), ","))
	fixture.intentMu.Unlock()
	switch {
	case request.Method == http.MethodPost && request.URL.Path == "/v1/sessions/operator":
		data, _ := io.ReadAll(request.Body)
		var body struct {
			Attach   bool   `json:"attach_human"`
			Protocol int    `json:"connector_protocol"`
			Client   string `json:"client"`
			Tab      string `json:"tab"`
		}
		if json.Unmarshal(data, &body) != nil || body.Protocol != 1 ||
			body.Attach && (body.Client == "" || !browserTabPattern.MatchString(body.Tab)) ||
			!body.Attach && (body.Client != "" || body.Tab != "") || request.Header.Get("Authorization") != "" {
			http.Error(writer, "bad bootstrap", http.StatusBadRequest)
			return
		}
		if body.Attach {
			fixture.bootstraps.Add(1)
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusCreated)
		protocol, _ := fixture.roomProtocol.Load().(string)
		_, _ = fmt.Fprintf(writer, `{"session_handle":%q,%s"session":{"expires_at":"2030-01-01T00:00:00Z"}}`, testCoreHandle, protocol)
	case request.URL.Path == "/v1/config" && request.Method == http.MethodGet,
		request.URL.Path == webUIConfigRoute && request.Method == http.MethodPut:
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(writer, `{"revision":"fixture"}`)
	case request.Method == http.MethodPost && request.URL.Path == "/v1/session:heartbeat":
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		fixture.heartbeats.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"session":{"expires_at":"2030-01-01T00:00:00Z"}}`)
	case request.Method == http.MethodPost && request.URL.Path == "/v1/activity":
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		if request.Header.Get(intentHeader) != intentUse || request.ContentLength > 0 {
			http.Error(writer, "bad activity", http.StatusBadRequest)
			return
		}
		fixture.activities.Add(1)
		writer.WriteHeader(http.StatusNoContent)
	case request.Method == http.MethodDelete && request.URL.Path == "/v1/session":
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		fixture.closes.Add(1)
		writer.WriteHeader(http.StatusNoContent)
	case request.Method == http.MethodGet && request.URL.Path == "/v1/messages":
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		fixture.intentMu.Lock()
		fixture.searches = append(fixture.searches, request.URL.Query().Get("q"))
		fixture.intentMu.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"messages":[],"has_more":false,"next_at_or_before_sequence":null}`)
	case request.Method == http.MethodGet && request.URL.Path == "/v1/messages:batch-get":
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(writer, request.URL.RawQuery)
	case request.URL.Path == "/v1/messages/msg_safe/reactions":
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		data, _ := io.ReadAll(request.Body)
		fixture.intentMu.Lock()
		fixture.reactions = append(fixture.reactions, request.Method+" "+request.URL.Path+"?"+request.URL.RawQuery+" "+
			request.Header.Get("Idempotency-Key")+" "+string(data))
		fixture.intentMu.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"reacted":true}`)
	case request.Method == http.MethodGet && request.URL.Path == "/v1/snapshot":
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"through_sequence":7,"project":{"display_name":"safe"}}`)
	case request.Method == http.MethodPost && request.URL.Path == "/v1/messages":
		if !fixture.authorized(request) || request.Header.Get("Idempotency-Key") != "idem-1" {
			http.Error(writer, "bad request", http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(request.Body)
		fixture.messageMu.Lock()
		previous, replay := fixture.messageBodies["idem-1"]
		if !replay {
			fixture.messageBodies["idem-1"] = string(data)
			fixture.messages.Add(1)
		}
		fixture.messageMu.Unlock()
		if replay && previous != string(data) {
			http.Error(writer, "idempotency body conflict", http.StatusConflict)
			return
		}
		if fixture.dropNextMessageResponse.Swap(false) {
			connection, _, err := writer.(http.Hijacker).Hijack()
			if err == nil {
				_ = connection.Close()
			}
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(writer, fmt.Sprintf(`{"message":{"id":"msg_safe"},"idempotency_replayed":%t}`, replay))
	case request.Method == http.MethodGet && request.URL.Path == "/v1/events":
		if !fixture.authorized(request) || request.Header.Get("Accept") != "text/event-stream" || request.URL.Query().Has("tab") || request.URL.Query().Get("after_sequence") != "0" {
			http.Error(writer, "bad stream", http.StatusBadRequest)
			return
		}
		fixture.streams.Add(1)
		defer fixture.streams.Add(-1)
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(writer, "event: live.snapshot\ndata: {}\n\n")
		writer.(http.Flusher).Flush()
		<-request.Context().Done()
	default:
		http.NotFound(writer, request)
	}
}

func (fixture *coreFixture) authorized(request *http.Request) bool {
	return !fixture.rejectAuth.Load() && request.Header.Get("Authorization") == teamupAuthorizationScheme+" "+testCoreHandle
}

func TestCoreClientRebootstrapsAfterProcessLocalSessionRejection(t *testing.T) {
	fixture := newCoreFixture(t)
	client := newCoreClient(fixture.socketPath, nil)
	ctx, cancel := context.WithTimeout(testBrowserContext(), time.Second)
	defer cancel()
	if err := client.bootstrapOperator(ctx); err != nil {
		t.Fatal(err)
	}

	fixture.rejectAuth.Store(true)
	response, err := client.authorizedRequest(ctx, http.MethodGet, "/v1/snapshot", nil, nil, intentPassive)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("rejected old session status = %s", response.Status)
	}

	fixture.rejectAuth.Store(false)
	response, err = client.authorizedRequest(ctx, http.MethodGet, "/v1/snapshot", nil, nil, intentPassive)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || fixture.bootstraps.Load() != 2 {
		t.Fatalf("rebootstrapped request status = %s, bootstraps = %d", response.Status, fixture.bootstraps.Load())
	}
}

func testBootstrap(t *testing.T, socketPath string) ClientBootstrap {
	return testBootstrapFor(t, socketPath, "prj_00000000000000000000000000")
}

func testBootstrapFor(t *testing.T, socketPath, projectID string) ClientBootstrap {
	t.Helper()
	root := t.TempDir()
	prepareTestProject(t, root, projectID)
	settingsFolder := filepath.Join(root, ".teamup", "config")
	if err := os.MkdirAll(settingsFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsFolder, "plugin.webui.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, ".teamup", "data", "plugins", webUIPluginID)
	schemaPath, err := filepath.Abs("schemas/plugin.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return ClientBootstrap{
		settingsSchemaPath: schemaPath,
		ConfigPath:         &config,
		DataPath:           config,
		ProtocolVersion:    supportedProtocolVersion,
		ProjectID:          projectID,
		ProjectRoot:        root,
		SocketPath:         socketPath,
		PluginID:           webUIPluginID,
	}
}

// runningLauncher addresses one test server: entryURL is the public entry P
// and baseURL the authenticated path A, both without their final "/".
type runningLauncher struct {
	instance  *launcher
	entryURL  string
	baseURL   string
	origin    string
	serveDone <-chan error
}

func startTestLauncher(t *testing.T, fixture *coreFixture, options Options) runningLauncher {
	t.Helper()
	return startTestLauncherFor(t, testBootstrap(t, fixture.socketPath), options)
}

func startTestLauncherFor(t *testing.T, bootstrap ClientBootstrap, options Options) runningLauncher {
	t.Helper()
	if options.HeartbeatInterval == 0 {
		options.HeartbeatInterval = time.Hour
	}
	if options.ShutdownTimeout == 0 {
		options.ShutdownTimeout = 100 * time.Millisecond
	}
	instance, err := newLauncher(bootstrap, options)
	if err != nil {
		t.Fatal(err)
	}
	done, err := instance.start(instance.bind)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.shutdown() })
	return runningFor(t, instance, done)
}

func runningFor(t *testing.T, instance *launcher, done <-chan error) runningLauncher {
	t.Helper()
	parsed, err := url.Parse(instance.publicAddress)
	if err != nil {
		t.Fatal(err)
	}
	origin := parsed.Scheme + "://" + parsed.Host
	return runningLauncher{instance: instance, entryURL: strings.TrimSuffix(instance.publicAddress, "/"),
		baseURL: origin + strings.TrimSuffix(instance.authenticatedPath, "/"), origin: origin, serveDone: done}
}

// currentPairingCode is the code the terminal shows now, advancing a due
// window as the pairing-code view does.
func currentPairingCode(running runningLauncher) string {
	running.instance.authMu.Lock()
	defer running.instance.authMu.Unlock()
	running.instance.advancePairingLocked(running.instance.options.Now())
	return displayPairingCode(running.instance.pairing.code)
}

// pairRequest posts a pairing attempt with the given code as a browser at
// the server's own origin would.
func pairRequest(t *testing.T, client *http.Client, running runningLauncher, name, code string) *http.Response {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"name": name, "code": code})
	request := browserRequest(t, http.MethodPost, running.entryURL+"/pair", nil, bytes.NewReader(body))
	request.Header.Set("Origin", running.origin)
	request.Header.Set("Content-Type", "application/json")
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// pairTestBrowser pairs with the current code and returns the cookie.
func pairTestBrowser(t *testing.T, running runningLauncher, name string) *http.Cookie {
	t.Helper()
	response := pairRequest(t, nil, running, name, currentPairingCode(running))
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || len(response.Cookies()) != 1 {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("pair = %s %q, cookies %#v", response.Status, data, response.Cookies())
	}
	var document struct {
		ClientID          string `json:"client_id"`
		AuthenticatedPath string `json:"authenticated_path"`
	}
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil || document.AuthenticatedPath != running.instance.authenticatedPath {
		t.Fatalf("pair response = %#v, %v", document, err)
	}
	return response.Cookies()[0]
}

func activationRequest(t *testing.T, running runningLauncher, cookie *http.Cookie) *http.Response {
	t.Helper()
	request := browserRequest(t, http.MethodPost, running.baseURL+"/browser-session:activate", cookie, strings.NewReader(`{}`))
	request.Header.Set("Origin", running.origin)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// activateTestBrowser activates a trusted cookie and returns its CSRF token.
func activateTestBrowser(t *testing.T, running runningLauncher, cookie *http.Cookie) string {
	t.Helper()
	response := activationRequest(t, running, cookie)
	defer response.Body.Close()
	var document struct {
		CSRF string `json:"csrf_token"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&document) != nil || document.CSRF == "" {
		t.Fatalf("activate = %s, %#v", response.Status, document)
	}
	return document.CSRF
}

// signInBrowser pairs a new browser and activates it.
func signInBrowser(t *testing.T, running runningLauncher) (*http.Cookie, string) {
	t.Helper()
	cookie := pairTestBrowser(t, running, "Test browser")
	return cookie, activateTestBrowser(t, running, cookie)
}

const testClientID = "wcl_0123456789abcdef0123456789abcdef"

// activatedTestLauncher is a bare launcher with one activated client, for
// handler tests that call the proxy directly; its cookie and CSRF token.
func activatedTestLauncher(core *coreClient) (*launcher, *http.Cookie, string) {
	instance := &launcher{core: core, stopped: testBrowserContext(), cookieName: "test-cookie", options: Options{Now: time.Now, TabLease: time.Minute, ShutdownTimeout: time.Second, AfterFunc: func(time.Duration, func()) TabLeaseTimer { return &tabTestTimer{} }}, tabLeases: map[string]*tabLease{},
		trust:     trustDocument{Clients: []trustedClient{{ID: testClientID, CredentialSHA256: credentialDigest("credential")}}},
		activated: map[string]string{testClientID: "csrf"}, lastUsed: map[string]time.Time{}, registry: map[string]map[*registration]bool{}}
	return instance, &http.Cookie{Name: "test-cookie", Value: testClientID + ".credential"}, "csrf"
}

func browserRequest(t *testing.T, method, target string, cookie *http.Cookie, body io.Reader) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		request.AddCookie(cookie)
	}
	if strings.Contains(request.URL.Path, "/api/") || strings.HasSuffix(request.URL.Path, "/browser-presence") {
		addTestBrowserIdentity(request)
	}
	return request
}

func TestPairActivateProxyAndReload(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	parsed, _ := url.Parse(running.origin)
	if parsed.Hostname() != "127.0.0.1" {
		t.Fatalf("listener host = %q", parsed.Hostname())
	}

	wrongHost := browserRequest(t, http.MethodGet, running.entryURL+"/", nil, nil)
	wrongHost.Host = "localhost"
	response, err := http.DefaultClient.Do(wrongHost)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusMisdirectedRequest || !strings.Contains(response.Header.Get("Content-Security-Policy"), "; media-src 'self' blob:;") || response.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("wrong-host response = %s, %#v", response.Status, response.Header)
	}
	_ = response.Body.Close()

	// The public entry knows only the project and its prefix, never A.
	response, err = http.Get(running.entryURL + "/entry")
	if err != nil {
		t.Fatal(err)
	}
	entryData, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || string(entryData) != `{"project_id":"prj_00000000000000000000000000","public_prefix":"/"}`+"\n" ||
		bytes.Contains(entryData, []byte(running.instance.trust.Namespace)) {
		t.Fatalf("entry = %s %q", response.Status, entryData)
	}

	missingOrigin := browserRequest(t, http.MethodPost, running.entryURL+"/pair", nil, strings.NewReader(fmt.Sprintf(`{"name":"x","code":%q}`, currentPairingCode(running))))
	missingOrigin.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(missingOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusForbidden || lockedTrust(running, func(instance *launcher) bool { return len(instance.trust.Clients) != 0 }) {
		t.Fatalf("missing-origin status = %s", response.Status)
	}
	_ = response.Body.Close()

	cookie := pairTestBrowser(t, running, "Laptop")
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != running.instance.authenticatedPath || cookie.Domain != "" || cookie.Secure ||
		cookie.MaxAge != browserCookieMaxAge || cookie.Name != "teamup_webui_prj_00000000000000000000000000" {
		t.Fatalf("cookie = %#v", cookie)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	authenticatedScope, _ := url.Parse(running.baseURL + "/")
	jar.SetCookies(authenticatedScope, []*http.Cookie{cookie})
	for _, outside := range []string{running.origin + "/", running.origin + "/unrelated-local-origin", running.entryURL + "/pair"} {
		scope, _ := url.Parse(outside)
		if sent := jar.Cookies(scope); len(sent) != 0 {
			t.Fatalf("path-scoped browser credential leaked to %s: %#v", outside, sent)
		}
	}

	// A trusted cookie alone reaches nothing until this run activates it.
	snapshot := browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/snapshot", cookie, nil)
	response, err = http.DefaultClient.Do(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unactivated snapshot = %s", response.Status)
	}

	probe := browserRequest(t, http.MethodGet, running.baseURL+"/browser-session", cookie, nil)
	response, err = http.DefaultClient.Do(probe)
	if err != nil {
		t.Fatal(err)
	}
	probeData, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !bytes.Contains(probeData, []byte(`"activation_required":true`)) || bytes.Contains(probeData, []byte("csrf")) {
		t.Fatalf("probe = %s %q", response.Status, probeData)
	}

	csrf := activateTestBrowser(t, running, cookie)
	// Activating again (a reload) keeps the run's token and opens no room session.
	if again := activateTestBrowser(t, running, cookie); again != csrf || fixture.bootstraps.Load() != 0 {
		t.Fatalf("reactivation token changed = %t, bootstraps = %d", again != csrf, fixture.bootstraps.Load())
	}

	snapshot = browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/snapshot", cookie, nil)
	response, err = http.DefaultClient.Do(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshotData, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || bytes.Contains(snapshotData, []byte(testCoreHandle)) || bytes.Contains(snapshotData, []byte(fixture.socketPath)) || fixture.bootstraps.Load() != 1 {
		t.Fatalf("snapshot status/body = %s %q, bootstraps = %d", response.Status, snapshotData, fixture.bootstraps.Load())
	}

	for _, privatePath := range []string{"/api/v1/sessions/operator", "/api/v1/session:heartbeat", "/api/v1/deliveries/del_x:start", "/api/v1/session/agent-status", "/api/v1/service-commands:claim", "/control/server"} {
		request := browserRequest(t, http.MethodPost, running.baseURL+privatePath, cookie, nil)
		request.Header.Set("Origin", running.origin)
		request.Header.Set("X-Teamup-CSRF", csrf)
		response, err = http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("private path %q status = %s", privatePath, response.Status)
		}
		_ = response.Body.Close()
	}

	message := browserRequest(t, http.MethodPost, running.baseURL+"/api/v1/messages", cookie, strings.NewReader(`{"content":"safe"}`))
	message.Header.Set("Origin", running.origin)
	message.Header.Set("Idempotency-Key", "idem-1")
	response, err = http.DefaultClient.Do(message)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusForbidden || fixture.messages.Load() != 0 {
		t.Fatalf("missing CSRF status = %s, messages = %d", response.Status, fixture.messages.Load())
	}
	_ = response.Body.Close()

	message = browserRequest(t, http.MethodPost, running.baseURL+"/api/v1/messages", cookie, strings.NewReader(`{"content":"safe"}`))
	message.Header.Set("Origin", "http://127.0.0.1:1")
	message.Header.Set("X-Teamup-CSRF", csrf)
	message.Header.Set("Idempotency-Key", "idem-1")
	response, err = http.DefaultClient.Do(message)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusForbidden || fixture.messages.Load() != 0 {
		t.Fatalf("wrong-origin status = %s, messages = %d", response.Status, fixture.messages.Load())
	}
	_ = response.Body.Close()

	message = browserRequest(t, http.MethodPost, running.baseURL+"/api/v1/messages", cookie, strings.NewReader(`{"content":"safe"}`))
	message.Header.Set("Origin", running.origin)
	message.Header.Set("X-Teamup-CSRF", csrf)
	message.Header.Set("Idempotency-Key", "idem-1")
	message.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(message)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || fixture.messages.Load() != 1 {
		t.Fatalf("message status = %s, messages = %d", response.Status, fixture.messages.Load())
	}
	_ = response.Body.Close()

	if err := running.instance.shutdown(); err != nil {
		t.Fatal(err)
	}
	if fixture.closes.Load() != 1 {
		t.Fatalf("session closes = %d", fixture.closes.Load())
	}
}

func TestProxyMarksPostCommitResponseLossAndDefinitePreSendFailure(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)
	send := func() *http.Response {
		t.Helper()
		request := browserRequest(t, http.MethodPost, running.baseURL+"/api/v1/messages", cookie, strings.NewReader(`{"content":"one exact body"}`))
		request.Header.Set("Origin", running.origin)
		request.Header.Set("X-Teamup-CSRF", csrf)
		request.Header.Set("Idempotency-Key", "idem-1")
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}

	fixture.dropNextMessageResponse.Store(true)
	response := send()
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadGateway || response.Header.Get("X-Teamup-Proxy-Admission") != "unknown" || fixture.messages.Load() != 1 {
		t.Fatalf("post-commit loss status = %s, admission = %q, messages = %d", response.Status, response.Header.Get("X-Teamup-Proxy-Admission"), fixture.messages.Load())
	}
	response = send()
	var replay struct {
		IdempotencyReplayed bool `json:"idempotency_replayed"`
	}
	decodeErr := json.NewDecoder(response.Body).Decode(&replay)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusCreated || decodeErr != nil || !replay.IdempotencyReplayed || fixture.messages.Load() != 1 {
		t.Fatalf("exact replay status = %s, replay = %#v, decode = %v, messages = %d", response.Status, replay, decodeErr, fixture.messages.Load())
	}

	// A failed operator bootstrap happens before this API request is constructed.
	running.instance.core.mu.Lock()
	running.instance.core.tabs = map[tabLoadKey]*tabConn{}
	running.instance.core.mu.Unlock()
	_ = fixture.server.Close()
	_ = fixture.listener.Close()
	response = send()
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadGateway || response.Header.Get("X-Teamup-Proxy-Admission") != "not-sent" || fixture.messages.Load() != 1 {
		t.Fatalf("pre-send failure status = %s, admission = %q, messages = %d", response.Status, response.Header.Get("X-Teamup-Proxy-Admission"), fixture.messages.Load())
	}
}

// Concurrent activations of one client all succeed with one token and no
// room session of their own.
func TestConcurrentActivationsShareOneToken(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie := pairTestBrowser(t, running, "Laptop")

	const contenders = 12
	tokens := make(chan string, contenders)
	var group sync.WaitGroup
	for range contenders {
		group.Add(1)
		go func() {
			defer group.Done()
			response := activationRequest(t, running, cookie)
			defer response.Body.Close()
			var document struct {
				CSRF string `json:"csrf_token"`
			}
			if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&document) != nil {
				tokens <- ""
				return
			}
			tokens <- document.CSRF
		}()
	}
	group.Wait()
	close(tokens)
	seen := map[string]bool{}
	for token := range tokens {
		seen[token] = true
	}
	if len(seen) != 1 || seen[""] || fixture.bootstraps.Load() != 0 {
		t.Fatalf("tokens = %d (empty %t), operator bootstraps = %d", len(seen), seen[""], fixture.bootstraps.Load())
	}
}

func TestCoreSSEFlushes(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, _ := signInBrowser(t, running)

	type stream struct {
		response *http.Response
		cancel   context.CancelFunc
	}
	open := func() stream {
		ctx, cancel := context.WithCancel(testBrowserContext())
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, running.baseURL+"/api/v1/events?after_sequence=0&tab=0123456789abcdef0123456789abcdef&load="+testLoadID, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.AddCookie(cookie)
		request.Header.Set("Origin", running.origin)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		line, err := bufio.NewReader(response.Body).ReadString('\n')
		if err != nil || line != "event: live.snapshot\n" {
			cancel()
			_ = response.Body.Close()
			t.Fatalf("first flushed line = %q, %v", line, err)
		}
		return stream{response: response, cancel: cancel}
	}
	opened := open()
	if fixture.streams.Load() != 1 {
		t.Fatalf("core streams = %d", fixture.streams.Load())
	}
	opened.cancel()
	_ = opened.response.Body.Close()
}

func TestTabLeaseNeverReplacesStreamsAndExpiresAllCalls(t *testing.T) {
	fixture := newCoreFixture(t)
	scheduler := &tabTestScheduler{}
	running := startTestLauncher(t, fixture, Options{TabLease: 180 * time.Second, AfterFunc: scheduler.afterFunc})
	cookie, _ := signInBrowser(t, running)
	openEvents := func(tab string) *http.Response {
		request := browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/events?after_sequence=0&tab="+tab, cookie, nil)
		request.Header.Set("Origin", running.origin)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(response.Body).ReadString('\n')
		if err != nil || line != "event: live.snapshot\n" {
			t.Fatalf("events = %q, %v", line, err)
		}
		return response
	}
	const firstTab = "0123456789abcdef0123456789abcdef"
	const secondTab = "fedcba9876543210fedcba9876543210"
	liveTabCount := func() int {
		running.instance.mu.Lock()
		defer running.instance.mu.Unlock()
		return running.instance.liveTabs
	}
	var responses []*http.Response
	firstEvents := openEvents(firstTab)
	responses = append(responses, firstEvents)
	waitFor(t, time.Second, func() bool { return fixture.streams.Load() == 1 && liveTabCount() == 1 })

	replacementEvents := openEvents(firstTab)
	responses = append(responses, replacementEvents)
	waitFor(t, time.Second, func() bool { return fixture.streams.Load() == 2 })
	tabs := liveTabCount()
	if tabs != 1 {
		t.Fatalf("replacement liveTabs = %d", tabs)
	}

	secondEvents := openEvents(secondTab)
	responses = append(responses, secondEvents)
	waitFor(t, time.Second, func() bool { return fixture.streams.Load() == 3 && liveTabCount() == 2 })

	scheduler.fireCurrent()
	waitFor(t, time.Second, func() bool { return fixture.streams.Load() == 0 && !running.instance.tabLive() })
	for _, response := range responses {
		_ = response.Body.Close()
	}
}

type tabTestTimer struct {
	stopped  bool
	callback func()
}

func (timer *tabTestTimer) Stop() bool { was := !timer.stopped; timer.stopped = true; return was }

type tabTestScheduler struct {
	mu     sync.Mutex
	timers []*tabTestTimer
}

func (scheduler *tabTestScheduler) afterFunc(_ time.Duration, callback func()) TabLeaseTimer {
	timer := &tabTestTimer{callback: callback}
	scheduler.mu.Lock()
	scheduler.timers = append(scheduler.timers, timer)
	scheduler.mu.Unlock()
	return timer
}
func (scheduler *tabTestScheduler) fireCurrent() {
	scheduler.mu.Lock()
	timers := append([]*tabTestTimer(nil), scheduler.timers...)
	scheduler.mu.Unlock()
	for _, timer := range timers {
		if !timer.stopped {
			timer.callback()
		}
	}
}

func TestEventStreamsRequireValidTab(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)
	for _, route := range []string{"/api/v1/events?after_sequence=0", "/api/v1/events?tab=BAD"} {
		request := browserRequest(t, http.MethodGet, running.baseURL+route, cookie, nil)
		request.URL.RawQuery = strings.SplitN(route, "?", 2)[len(strings.SplitN(route, "?", 2))-1]
		if !strings.Contains(route, "?") {
			request.URL.RawQuery = ""
		}
		request.Header.Set("Origin", running.origin)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s = %s", route, response.Status)
		}
	}
	if fixture.streams.Load() != 0 {
		t.Fatalf("invalid tabs registered %d core streams", fixture.streams.Load())
	}
	alive := browserRequest(t, http.MethodPost, running.baseURL+"/browser-session:alive", cookie, strings.NewReader(`{"tab":"0123456789abcdef0123456789abcdef","load":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`))
	alive.Header.Set("Origin", running.origin)
	alive.Header.Set("Content-Type", "application/json")
	alive.Header.Set("X-Teamup-CSRF", csrf)
	response, err := http.DefaultClient.Do(alive)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var document struct {
		Renew int64 `json:"renew_after_ms"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&document) != nil || document.Renew != 30_000 {
		t.Fatalf("alive = %s %#v", response.Status, document)
	}
	running.instance.mu.Lock()
	entries := len(running.instance.tabLeases)
	running.instance.mu.Unlock()
	if entries != 1 {
		t.Fatalf("alive did not establish one bounded pair lease: %d", entries)
	}
	extra := browserRequest(t, http.MethodPost, running.baseURL+"/browser-session:alive", cookie, strings.NewReader(`{"tab":"0123456789abcdef0123456789abcdef","client_id":"wcl_bad"}`))
	extra.Header.Set("Origin", running.origin)
	extra.Header.Set("Content-Type", "application/json")
	extra.Header.Set("X-Teamup-CSRF", csrf)
	extraResponse, err := http.DefaultClient.Do(extra)
	if err != nil {
		t.Fatal(err)
	}
	_ = extraResponse.Body.Close()
	if extraResponse.StatusCode != http.StatusBadRequest {
		t.Fatalf("alive extra field = %s", extraResponse.Status)
	}
}

func TestTabLeaseStaleTimerAndSlotOnlyCleanup(t *testing.T) {
	fixture := newCoreFixture(t)
	scheduler := &tabTestScheduler{}
	launcher, err := newLauncher(testBootstrap(t, fixture.socketPath), Options{TabLease: time.Minute, AfterFunc: scheduler.afterFunc})
	if err != nil {
		t.Fatal(err)
	}
	roomParent, cancelRoom := context.WithCancel(testBrowserContext())
	siblingParent, cancelSibling := context.WithCancel(testBrowserContext())
	room, releaseRoom := launcher.claimTabStream(roomParent, testClientID, "0123456789abcdef0123456789abcdef", testLoadID)
	sibling, releaseSibling := launcher.claimTabStream(siblingParent, testClientID, "0123456789abcdef0123456789abcdef", testLoadID)
	launcher.renewTab(testClientID, "0123456789abcdef0123456789abcdef", testLoadID)
	scheduler.mu.Lock()
	stale := scheduler.timers[0]
	current := scheduler.timers[len(scheduler.timers)-1]
	scheduler.mu.Unlock()
	stale.callback()
	select {
	case <-room.Done():
		t.Fatal("stale timer ended room")
	case <-sibling.Done():
		t.Fatal("stale timer ended sibling")
	default:
	}
	cancelRoom()
	releaseRoom()
	select {
	case <-sibling.Done():
		t.Fatal("room end cancelled room sibling")
	default:
	}
	launcher.mu.Lock()
	entries, tabs := len(launcher.tabLeases), launcher.liveTabs
	launcher.mu.Unlock()
	if entries != 1 || tabs != 1 {
		t.Fatalf("after room end entries=%d liveTabs=%d", entries, tabs)
	}
	current.callback()
	select {
	case <-sibling.Done():
	case <-time.After(time.Second):
		t.Fatal("current timer did not expire room sibling")
	}
	cancelSibling()
	releaseSibling()
}

func TestTabLeaseSurvivesCoreOutage(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	running.instance.renewTab(testClientID, testTabID, testLoadID)
	if err := fixture.server.Close(); err != nil {
		t.Fatal(err)
	}
	if !running.instance.tabLive() {
		t.Fatal("core outage ended live lease")
	}
	select {
	case <-running.instance.stop:
		t.Fatal("launcher stopped during core outage")
	default:
	}
	running.instance.cancelTabLeases(testClientID)
	select {
	case <-running.instance.stop:
		t.Fatal("launcher stopped after last lease ended")
	default:
	}
}

// The client never stops on its own: neither while no browser has signed in
// nor after a signed-in browser has no open stream.
func TestLauncherNeverStopsOnItsOwn(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	stillRunning := func(phase string) {
		t.Helper()
		select {
		case <-running.instance.stop:
			t.Fatalf("launcher stopped on its own %s", phase)
		case <-time.After(150 * time.Millisecond):
		}
	}
	stillRunning("before any browser signed in")
	if fixture.bootstraps.Load() != 0 {
		t.Fatalf("bootstraps = %d", fixture.bootstraps.Load())
	}
	_, _ = signInBrowser(t, running)
	stillRunning("after sign-in with no open stream")
}

// Two projects' servers on one host keep separate cookies: the names differ
// by project and each is scoped to its own authenticated path.
func TestConcurrentLaunchersKeepIndependentBrowserSessions(t *testing.T) {
	fixture := newCoreFixture(t)
	first := startTestLauncherFor(t, testBootstrapFor(t, fixture.socketPath, "prj_00000000000000000000000004"), Options{})
	second := startTestLauncherFor(t, testBootstrapFor(t, fixture.socketPath, "prj_00000000000000000000000008"), Options{})
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	for _, running := range []runningLauncher{first, second} {
		response := pairRequest(t, client, running, "Laptop", currentPairingCode(running))
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("pair %s = %s", running.entryURL, response.Status)
		}
	}
	if first.instance.cookieName == second.instance.cookieName || first.instance.authenticatedPath == second.instance.authenticatedPath {
		t.Fatalf("cookie names %q, paths %q", first.instance.cookieName, first.instance.authenticatedPath)
	}
	for _, running := range []runningLauncher{first, second} {
		scope, _ := url.Parse(running.baseURL + "/")
		if sent := jar.Cookies(scope); len(sent) != 1 || sent[0].Name != running.instance.cookieName {
			t.Fatalf("cookies sent to %s = %#v", running.baseURL, sent)
		}
		response, requestErr := client.Get(running.baseURL + "/browser-session")
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("browser session %s = %s", running.baseURL, response.Status)
		}
	}
}

func TestHeartbeatRunsUntilShutdown(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{HeartbeatInterval: 15 * time.Millisecond})
	cookie, _ := signInBrowser(t, running)
	response, err := http.DefaultClient.Do(browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/snapshot", cookie, nil))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	waitFor(t, time.Second, func() bool { return fixture.heartbeats.Load() >= 2 })
	if err := running.instance.shutdown(); err != nil {
		t.Fatal(err)
	}
	if fixture.closes.Load() != 1 {
		t.Fatalf("session closes = %d", fixture.closes.Load())
	}
}

func TestRunUsesInjectedBrowserOpener(t *testing.T) {
	fixture := newCoreFixture(t)
	ctx, cancel := context.WithCancel(testBrowserContext())
	defer cancel()
	opened := make(chan string, 1)
	err := Run(ctx, testBootstrap(t, fixture.socketPath), Options{
		ShutdownTimeout: time.Second,
		OpenBrowser: func(_ context.Context, target string) error {
			opened <- target
			cancel()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	openedURL := <-opened
	parsed, err := url.Parse(openedURL)
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/" || parsed.Fragment != "" || parsed.RawQuery != "" {
		t.Fatalf("injected opener target = %q, %v", openedURL, err)
	}
	if fixture.bootstraps.Load() != 0 {
		t.Fatalf("opener created operator session: %d", fixture.bootstraps.Load())
	}
}

func TestRunCancelsHungBrowserOpenerOnStop(t *testing.T) {
	fixture := newCoreFixture(t)
	openerStopped := make(chan struct{})
	ctx, cancel := context.WithTimeout(testBrowserContext(), 40*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := Run(ctx, testBootstrap(t, fixture.socketPath), Options{
		ShutdownTimeout: time.Second,
		OpenBrowser: func(ctx context.Context, _ string) error {
			<-ctx.Done()
			close(openerStopped)
			return ctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("Run did not stop when its context ended")
	}
	select {
	case <-openerStopped:
	case <-time.After(time.Second):
		t.Fatal("hung browser opener was not cancelled")
	}
}

// browserRouteCases is shared with the allowlist file test, which probes the file with every path spelled out here.
var browserRouteCases = []struct {
	method string
	path   string
	want   bool
}{
	{http.MethodGet, "/v1/workers/open-commands", true},
	{http.MethodGet, "/v1/messages", true},
	{http.MethodGet, "/v1/messages/msg_1", true},
	{http.MethodGet, "/v1/deliveries", false},
	{http.MethodGet, "/v1/deliveries/del_1", false},
	{http.MethodGet, "/v1/events", true},
	{http.MethodPost, "/v1/messages", true},
	{http.MethodPost, "/v1/messages/msg_1/deliveries", false},
	{http.MethodGet, "/v1/messages/msg_1/reactions", true},
	{http.MethodPost, "/v1/messages/msg_1/reactions", true},
	{http.MethodDelete, "/v1/messages/msg_1/reactions", true},
	{http.MethodPut, "/v1/messages/msg_1/reactions", false},
	{http.MethodGet, "/v1/messages/msg_1/reactions/extra", false},
	{http.MethodPost, "/v1/messages//reactions", false},
	{http.MethodDelete, "/v1/messages/msg_1", false},
	{http.MethodPost, "/v1/messages/msg_1/question-batch:submit", true},
	{http.MethodPost, "/v1/messages/msg_1/question-batch:withdraw", true},
	{http.MethodPost, "/v1/messages/msg_1/question-batch:delete", false},
	{http.MethodGet, "/v1/messages/msg_1/question-batch:submit", false},
	{http.MethodPost, "/v1/messages//question-batch:submit", false},
	{http.MethodGet, "/v1/members/mem_1/question-batches", true},
	{http.MethodPost, "/v1/members/mem_1/question-batches", false},
	{http.MethodPost, "/v1/operator/mentions-backfill", false},
	{http.MethodGet, "/v1/members/mem_1/inbox", true},
	{http.MethodGet, "/v1/members/mem_1/inbox/summary", false},
	{http.MethodGet, "/v1/members/mem_1/notices/ntc_1", false},
	{http.MethodGet, "/v1/members/mem_1/notices", false},
	{http.MethodGet, "/v1/members/mem_1/room-actions", false},
	{http.MethodPost, "/v1/members/mem_1/room-actions", false},
	{http.MethodPut, "/v1/members/mem_1/room-actions", false},
	{http.MethodDelete, "/v1/members/mem_1/room-actions", false},
	{http.MethodGet, "/v1/members/mem_1/room-actions/extra", false},
	{http.MethodGet, "/v1/members/mem_1/room-action", false},
	{http.MethodGet, "/v1/members/mem_1/profile", false},
	{http.MethodGet, "/v1/members/mem_1/inbox/other", false},
	{http.MethodPost, "/v1/members/mem_1/inbox:seen", true},
	{http.MethodPost, "/v1/activity", false},
	{http.MethodPost, "/v1/session:use", true},
	{http.MethodGet, "/v1/session:use", false},
	{http.MethodGet, "/v1/members/mem_1/unread", true},
	{http.MethodPost, "/v1/members/mem_1/unread", false},
	{http.MethodGet, "/v1/members/mem_1/unread/extra", false},
	{http.MethodGet, "/v1/members/mem_1/inbox-cursor", false},
	{http.MethodPut, "/v1/members/mem_1/inbox-cursor", false},
	{http.MethodPost, "/v1/services/svc_1/commands", false},
	{http.MethodGet, "/v1/plugins", true},
	{http.MethodGet, "/v1/config", true},
	{http.MethodPut, "/v1/config", false},
	{http.MethodPost, "/v1/config:reload", true},
	{http.MethodGet, "/v1/config/settings", false},
	{http.MethodPut, "/v1/config/settings", true},
	{http.MethodPut, "/v1/config/plugins/teamup.session-manager", true},
	{http.MethodPut, "/v1/config/plugins/other.plugin", true},
	{http.MethodPut, "/v1/config/plugins/other.plugin/extra", false},
	{http.MethodGet, "/v1/config/plugins/teamup.session-manager", false},
	{http.MethodGet, "/v1/project", true},
	{http.MethodGet, "/v1/project/limits", false},
	{http.MethodGet, "/v1/project/agents-after-server-restart", false},
	{http.MethodPut, "/v1/project/agents-after-server-restart", false},
	{http.MethodPost, "/v1/project/agents-after-server-restart", false},
	{http.MethodGet, "/v1/project/agents-after-server-restart/extra", false},
	{http.MethodPut, "/v1/plugins/teamup.session-manager/enablement", true},
	{http.MethodPost, "/v1/plugins/teamup.session-manager:restart", true},
	{http.MethodGet, "/v1/services", false},
	{http.MethodGet, "/v1/service-commands/cmd_1", false},
	{http.MethodPost, "/v1/channels/chn_1:archive", true},
	{http.MethodPost, "/v1/channels/chn_1:delete", true},
	{http.MethodPost, "/v1/members/mem_1:restore", false},
	{http.MethodGet, "/v1/members/mem_1/delivery-fence", false},
	{http.MethodPost, "/v1/members/mem_1:fence-deliveries", false},
	{http.MethodPost, "/v1/members/mem_1:release-deliveries", false},
	{http.MethodPost, "/v1/members/mem_1:recover-deliveries", false},
	{http.MethodPost, "/v1/members/mem_1/queue:clear", false},
	{http.MethodPost, "/v1/managed/members/mem_1:fence-deliveries", false},
	{http.MethodPost, "/v1/session/delivery-inputs:start", false},
	{http.MethodPost, "/v1/delivery-inputs/inp_1:finish", false},
	{http.MethodPost, "/v1/service-commands/cmd_1:cancel", false},
	{http.MethodPost, "/v1/service-commands/cmd_1:report-result", false},
	{http.MethodPost, "/v1/service-commands:claim", false},
	{http.MethodPost, "/v1/deliveries/del_1:start", false},
	{http.MethodPost, "/v1/sessions/operator", false},
	{http.MethodDelete, "/v1/session", false},
	{http.MethodGet, "/v1/../control/status", false},
}

func TestBrowserRouteAllowlist(t *testing.T) {
	for _, test := range browserRouteCases {
		_, got := browserRouteAllowed(test.method, test.path, "")
		if got != test.want {
			t.Errorf("%s %s allowed = %t, want %t", test.method, test.path, got, test.want)
		}
	}
}

type budgetTransport func(*http.Request) (*http.Response, error)

func TestBrowserSessionUseKeepsMutationChecks(t *testing.T) {
	const origin = "http://127.0.0.1:12345"
	for _, tc := range []struct {
		name, method, route, origin, csrf string
		want                              int
	}{
		{"use", http.MethodPost, "/api/v1/session:use", origin, "csrf", http.StatusNoContent},
		{"old path removed", http.MethodPost, "/api/v1/activity", origin, "csrf", http.StatusNotFound},
		{"read refused", http.MethodGet, "/api/v1/session:use", origin, "csrf", http.StatusNotFound},
		{"csrf required", http.MethodPost, "/api/v1/session:use", origin, "", http.StatusForbidden},
		{"same origin required", http.MethodPost, "/api/v1/session:use", "http://other.test", "csrf", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			core := newCoreClient("unused", nil)
			core.tabs = map[tabLoadKey]*tabConn{{testTabID, testLoadID}: {clientID: testClientID, handle: testCoreHandle}}
			core.httpClient.Transport = budgetTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				if request.Method != http.MethodPost || request.URL.Path != "/v1/activity" || request.Header.Get(intentHeader) != intentUse || request.Body != nil {
					t.Fatalf("unexpected core request: %s %s intent=%q body=%v", request.Method, request.URL.Path, request.Header.Get(intentHeader), request.Body)
				}
				return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: http.NoBody}, nil
			})
			instance, cookie, _ := activatedTestLauncher(core)
			request := httptest.NewRequest(tc.method, origin+tc.route, nil)
			addTestBrowserIdentity(request)
			request.AddCookie(cookie)
			request.Header.Set("Origin", tc.origin)
			request.Header.Set("X-Teamup-CSRF", tc.csrf)
			recorder := httptest.NewRecorder()
			instance.proxyAPI(recorder, request, tc.route)
			if recorder.Code != tc.want {
				t.Fatalf("status=%d, want %d: %s", recorder.Code, tc.want, recorder.Body.String())
			}
			wantCalls := 0
			if tc.want == http.StatusNoContent {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatalf("core calls=%d, want %d", calls, wantCalls)
			}
		})
	}
}

func (transport budgetTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

// Sends return at admission, so no browser request carries a send budget.
// Reads and the acknowledgment of presented mail are passive; other writes,
// including the explicit /v1/activity use, are a use. A bodiless request stays
// bodiless upstream.
func TestProxyIntentAndNoSendBudget(t *testing.T) {
	type observed struct {
		intent   string
		body     string
		bodiless bool
	}
	seen := map[string]observed{}
	core := newCoreClient("unused", nil)
	core.tabs = map[tabLoadKey]*tabConn{{testTabID, testLoadID}: {clientID: testClientID, handle: testCoreHandle}}
	core.httpClient.Transport = budgetTransport(func(request *http.Request) (*http.Response, error) {
		if _, bounded := request.Context().Deadline(); bounded {
			t.Fatalf("%s %s gained a deadline", request.Method, request.URL.Path)
		}
		var body []byte
		if request.Body != nil {
			body, _ = io.ReadAll(request.Body)
		}
		seen[request.Method+" "+request.URL.Path] = observed{request.Header.Get(intentHeader), string(body), request.Body == nil}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})
	const testOrigin = "http://127.0.0.1:12345"
	instance, cookie, _ := activatedTestLauncher(core)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/snapshot", ""},
		{http.MethodGet, "/api/v1/members/mem_1/inbox", ""},
		{http.MethodGet, "/api/v1/messages/msg_1", ""},
		{http.MethodPost, "/api/v1/messages", `{"priority":"urgent"}`},
		{http.MethodPost, "/api/v1/members/mem_1/inbox:seen", `{"ids":["msg_1"]}`},
		{http.MethodPost, "/api/v1/session:use", ""},
		{http.MethodPut, "/api/v1/session/human-status", `{"state":"away","automatic":true}`},
		{http.MethodPost, "/api/v1/session/human-activity", ``},
	} {
		var body io.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		}
		request := httptest.NewRequest(tc.method, testOrigin+tc.path, body)
		addTestBrowserIdentity(request)
		request.AddCookie(cookie)
		request.Header.Set("Origin", testOrigin)
		request.Header.Set("X-Teamup-CSRF", "csrf")
		recorder := httptest.NewRecorder()
		instance.proxyAPI(recorder, request, tc.path)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", tc.path, recorder.Code, recorder.Body.String())
		}
	}
	want := map[string]observed{
		"GET /v1/snapshot":                  {intent: intentPassive, bodiless: true},
		"GET /v1/members/mem_1/inbox":       {intent: intentPassive, bodiless: true},
		"GET /v1/messages/msg_1":            {intent: intentPassive, bodiless: true},
		"POST /v1/messages":                 {intent: intentUse, body: `{"priority":"urgent"}`},
		"POST /v1/members/mem_1/inbox:seen": {intent: intentPassive, body: `{"ids":["msg_1"]}`},
		"POST /v1/activity":                 {intent: intentUse, bodiless: true},
		"PUT /v1/session/human-status":      {intent: intentPassive, body: `{"state":"away","automatic":true}`},
		"POST /v1/session/human-activity":   {intent: intentPassive, bodiless: true},
	}
	for key, expected := range want {
		if got, ok := seen[key]; !ok || got != expected {
			t.Errorf("%s = %+v (seen %t), want %+v", key, got, ok, expected)
		}
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition did not become true")
}

func TestLauncherDoesNotServeSourceMaps(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie := pairTestBrowser(t, running, "Source map check")

	for _, asset := range []struct {
		name string
		want int
	}{{"app.js", http.StatusOK}, {"app.js.map", http.StatusNotFound}} {
		response, err := http.DefaultClient.Do(browserRequest(t, http.MethodGet, running.baseURL+"/"+asset.name, cookie, nil))
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != asset.want {
			t.Errorf("GET %s returned %d, want %d", asset.name, response.StatusCode, asset.want)
		}
	}
}

func TestMainPackageBuildInputsRemainCredentialFree(t *testing.T) {
	data, err := os.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"TEAMUP_CLIENT_BOOTSTRAP_FD", "socket_path", "session_handle", testCoreHandle} {
		if bytes.Contains(data, []byte(private)) {
			t.Fatalf("browser asset contains private term %q", private)
		}
	}
}

func TestCoreClientIntentAndGoneServerClose(t *testing.T) {
	fixture := newCoreFixture(t)
	client := newCoreClient(fixture.socketPath, nil)
	ctx, cancel := context.WithTimeout(testBrowserContext(), time.Second)
	defer cancel()
	if err := client.bootstrapOperator(ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	// A passive read after a 401 bootstraps again as passive.
	fixture.rejectAuth.Store(true)
	response, err := client.authorizedRequest(ctx, http.MethodGet, "/v1/snapshot", nil, nil, intentPassive)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	fixture.rejectAuth.Store(false)
	response, err = client.authorizedRequest(ctx, http.MethodGet, "/v1/snapshot", nil, nil, intentPassive)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	want := []string{
		"POST /v1/sessions/operator use",
		"POST /v1/session:heartbeat passive",
		"GET /v1/snapshot passive",
		"POST /v1/sessions/operator passive",
		"GET /v1/snapshot passive",
	}
	if got := fixture.recordedIntents(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("intents =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The room stops while the tab is open: closing finds nothing to close.
	_ = fixture.server.Close()
	_ = fixture.listener.Close()
	_ = os.Remove(fixture.socketPath)
	if err := client.close(ctx); err != nil {
		t.Fatalf("close after the room stopped = %v", err)
	}
}

func TestCoreGoneOnlyForVerifiedAbsence(t *testing.T) {
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "unix", Err: err} }
	for name, err := range map[string]error{
		"refused": dial(syscall.ECONNREFUSED),
		"absent":  dial(&os.SyscallError{Syscall: "connect", Err: syscall.ENOENT}),
	} {
		if !coreGone(err) {
			t.Errorf("%s was not treated as absence", name)
		}
	}
	for name, err := range map[string]error{
		"permission": dial(syscall.EACCES),
		"timeout":    dial(context.DeadlineExceeded),
		"cancelled":  dial(context.Canceled),
		"resources":  dial(syscall.EMFILE),
		"read":       &net.OpError{Op: "read", Net: "unix", Err: syscall.ECONNREFUSED},
		"plain":      errors.New("refused"),
	} {
		if coreGone(err) {
			t.Errorf("%s was treated as proof of absence", name)
		}
	}
	// close keeps a non-absence dial failure as an error.
	client := newCoreClient("unused", nil)
	client.tabs = map[tabLoadKey]*tabConn{{testTabID, testLoadID}: {clientID: testClientID, handle: testCoreHandle}}
	client.httpClient.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, dial(syscall.EACCES)
	}}
	if err := client.close(testBrowserContext()); err == nil {
		t.Fatal("a permission failure on close was treated as a clean close")
	}
}

func TestRunPrintsStartupAndSurvivesBrowserOpenFailure(t *testing.T) {
	fixture := newCoreFixture(t)
	ctx, cancel := context.WithCancel(testBrowserContext())
	defer cancel()
	var output safeBuffer
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, testBootstrap(t, fixture.socketPath), Options{
			ShutdownTimeout: time.Second,
			Output:          &output,
			OpenBrowser:     func(context.Context, string) error { return errors.New("no display") },
		})
	}()
	waitFor(t, time.Second, func() bool { return strings.Contains(output.String(), "Could not open a browser") })
	select {
	case err := <-done:
		t.Fatalf("Run stopped after the browser could not open: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	text := output.String()
	link := regexp.MustCompile(`Teamup Web UI: (http://127\.0\.0\.1:(\d+)/) · pairing code [0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4} \(until \d\d:\d\d:\d\d\)\n`).FindStringSubmatch(text)
	if !strings.Contains(text, "Teamup Web UI is listening on 127.0.0.1:") || link == nil || strings.Contains(text, "\x1b") ||
		!strings.Contains(text, "forward port "+link[2]) || !strings.Contains(text, "Ctrl-C") ||
		!strings.Contains(text, "teamup config set webui.listen_host 0.0.0.0") || strings.Contains(text, "port changes each start") {
		t.Fatalf("startup output = %q", text)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if final := output.String(); !strings.Contains(final, "Stopping the Web UI") || !strings.HasSuffix(final, "Web UI stopped.\n") {
		t.Fatalf("shutdown output = %q", final)
	}
}

type safeBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// A use finds the on-demand core stopped, wakes it and is served; a passive
// request never wakes it.
func TestUseWakesStoppedCoreButPassiveDoesNot(t *testing.T) {
	fixture := newCoreFixture(t)
	if err := fixture.server.Close(); err != nil {
		t.Fatal(err)
	}
	_ = fixture.listener.Close()
	var wakes atomic.Int32
	wake := func(context.Context) error {
		wakes.Add(1)
		listener, err := listenTestCore(fixture.socketPath)
		if err != nil {
			return err
		}
		server := &http.Server{Handler: http.HandlerFunc(fixture.handle)}
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() { _ = server.Close() })
		return nil
	}
	client := newCoreClient(fixture.socketPath, wake)
	ctx, cancel := context.WithTimeout(testBrowserContext(), 2*time.Second)
	defer cancel()
	if _, err := client.authorizedRequest(ctx, http.MethodGet, "/v1/snapshot", nil, nil, intentPassive); err == nil {
		t.Fatal("passive request reached a stopped core")
	}
	if wakes.Load() != 0 {
		t.Fatalf("passive request woke the core %d times", wakes.Load())
	}
	if err := client.bootstrapOperator(ctx); err != nil {
		t.Fatalf("use did not wake the stopped core: %v", err)
	}
	if wakes.Load() != 1 || fixture.bootstraps.Load() != 1 {
		t.Fatalf("wakes=%d bootstraps=%d", wakes.Load(), fixture.bootstraps.Load())
	}

	failing := newCoreClient(testCoreSocketPath(t), func(context.Context) error { return errors.New("no core") })
	if err := failing.bootstrapOperator(ctx); err == nil || !strings.Contains(err.Error(), "wake the project server") {
		t.Fatalf("failed wake error = %v", err)
	}
}

// A live lease pulses activity, and renewal extends that liveness. Stream
// disconnection does not end it; only expiry/revocation stops future pulses.
func TestLiveTabPulsesActivity(t *testing.T) {
	fixture := newCoreFixture(t)
	scheduler := &tabTestScheduler{}
	running := startTestLauncher(t, fixture, Options{HeartbeatInterval: 10 * time.Millisecond, ActivityInterval: 20 * time.Millisecond, AfterFunc: scheduler.afterFunc})
	time.Sleep(60 * time.Millisecond)
	if fixture.activities.Load() != 0 {
		t.Fatalf("activity without a lease: %d", fixture.activities.Load())
	}
	running.instance.renewTab(testClientID, testTabID, testLoadID)
	waitFor(t, time.Second, func() bool { return fixture.activities.Load() >= 3 })
	running.instance.renewTab(testClientID, testTabID, testLoadID)
	scheduler.fireCurrent()
	if running.instance.tabLive() {
		t.Fatal("expired tab stayed live")
	}
	settled := fixture.activities.Load()
	time.Sleep(80 * time.Millisecond)
	if fixture.activities.Load() > settled+1 {
		t.Fatalf("activity after expiry: %d -> %d", settled, fixture.activities.Load())
	}
	fixture.intentMu.Lock()
	defer fixture.intentMu.Unlock()
	if slices.Contains(fixture.intents, "POST /v1/session:heartbeat use") {
		t.Fatal("session heartbeat was sent as a use")
	}
}

// A wake is bound to the request that needed it: cancelling the request
// cancels the wake and frees the next one, and a closed client never wakes.
func TestWakeHonorsCallerCancellation(t *testing.T) {
	absent := testCoreSocketPath(t)
	wakeCancelled := make(chan struct{})
	var wakes atomic.Int32
	client := newCoreClient(absent, func(ctx context.Context) error {
		wakes.Add(1)
		<-ctx.Done()
		close(wakeCancelled)
		return ctx.Err()
	})
	ctx, cancel := context.WithTimeout(testBrowserContext(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := client.bootstrapOperator(ctx); err == nil {
		t.Fatal("bootstrap succeeded without a core")
	}
	select {
	case <-wakeCancelled:
	case <-time.After(time.Second):
		t.Fatalf("hung wake outlived its request (wakes=%d)", wakes.Load())
	}
	if time.Since(started) > time.Second {
		t.Fatal("request did not end with its context")
	}
	// The slot is free again: a new, already-cancelled request does not wait.
	cancelled, cancelNow := context.WithCancel(testBrowserContext())
	cancelNow()
	if err := client.wakeOnce(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wake = %v", err)
	}
	closeContext, cancelClose := context.WithTimeout(testBrowserContext(), time.Second)
	defer cancelClose()
	_ = client.close(closeContext)
	if err := client.wakeOnce(testBrowserContext()); err == nil {
		t.Fatal("closed client woke the server")
	}
	if wakes.Load() != 1 {
		t.Fatalf("wakes = %d", wakes.Load())
	}
}

// pairStatus pairs with the current code under an explicit Host and Origin,
// as a browser on another name would.
func pairStatus(t *testing.T, running runningLauncher, host, origin string) int {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, running.entryURL+"/pair", strings.NewReader(fmt.Sprintf(`{"name":"x","code":%q}`, currentPairingCode(running))))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = host
	request.Header.Set("Origin", origin)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func TestListenWildcardAcceptsAnyHostOnItsPort(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{Listen: "0.0.0.0:0"})
	port := running.instance.port
	if !running.instance.anyHost || running.instance.publicAddress != "http://127.0.0.1:"+port+"/" {
		t.Fatalf("wildcard launcher address = %s", running.instance.publicAddress)
	}
	if status := pairStatus(t, running, "other.example:1", "http://other.example:1"); status != http.StatusMisdirectedRequest {
		t.Fatalf("wrong port status = %d", status)
	}
	if status := pairStatus(t, running, "my-box.lan:"+port, "http://elsewhere.lan:"+port); status != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d", status)
	}
	if status := pairStatus(t, running, "my-box.lan:"+port, "http://my-box.lan:"+port); status != http.StatusOK {
		t.Fatalf("same-origin sign-in by host name = %d", status)
	}
}

func TestListenSpecificAddressAcceptsOnlyItself(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{Listen: "127.0.0.1:0"})
	port := running.instance.port
	if status := pairStatus(t, running, "localhost:"+port, "http://localhost:"+port); status != http.StatusMisdirectedRequest {
		t.Fatalf("unrequested host name status = %d", status)
	}
	other := testBootstrapFor(t, fixture.socketPath, "prj_00000000000000000000000004")
	named := startTestLauncherFor(t, other, Options{Listen: "localhost:0"})
	namedPort := named.instance.port
	if status := pairStatus(t, named, "localhost:"+namedPort, "http://localhost:"+namedPort); status != http.StatusOK {
		t.Fatalf("requested host name status = %d", status)
	}
}

func TestListenRejectsMalformedAddress(t *testing.T) {
	fixture := newCoreFixture(t)
	instance, err := newLauncher(testBootstrap(t, fixture.socketPath), Options{Listen: "7326"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := instance.start(instance.bind); err == nil || !strings.Contains(err.Error(), "HOST:PORT") {
		t.Fatalf("malformed listen error = %v", err)
	}
}

// Browsers omit the default port 80 and lowercase host names; the host and
// origin checks compare authorities the same way.
func TestHostAndOriginNormalization(t *testing.T) {
	specific := &launcher{port: "80", aliases: map[string]bool{
		normalAuthority("127.0.0.1:80"): true, normalAuthority("Box.LAN:80"): true,
	}}
	for host, want := range map[string]bool{
		"127.0.0.1": true, "127.0.0.1:80": true, "box.lan": true, "BOX.lan:80": true,
		"127.0.0.1:81": false, "other.lan": false, "": false,
	} {
		if got := specific.acceptsHost(host); got != want {
			t.Errorf("specific acceptsHost(%q) = %t", host, got)
		}
	}
	wildcard := &launcher{port: "80", anyHost: true}
	for host, want := range map[string]bool{"my-box": true, "My-Box:80": true, "[::1]": true, "my-box:81": false} {
		if got := wildcard.acceptsHost(host); got != want {
			t.Errorf("wildcard acceptsHost(%q) = %t", host, got)
		}
	}
	for _, test := range []struct {
		host, origin string
		absentOK     bool
		want         bool
	}{
		{"127.0.0.1", "http://127.0.0.1", false, true},
		{"127.0.0.1", "http://127.0.0.1:80", false, true},
		{"Box.LAN:7326", "http://box.lan:7326", false, true},
		{"127.0.0.1:7326", "http://127.0.0.1:7327", false, false},
		{"127.0.0.1:7326", "http://evil.example:7326", false, false},
		{"127.0.0.1:7326", "https://127.0.0.1:7326", false, false},
		{"127.0.0.1:7326", "", false, false},
		{"127.0.0.1:7326", "", true, true},
	} {
		request := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
		request.Host = test.host
		if test.origin != "" {
			request.Header.Set("Origin", test.origin)
		}
		if got := (&launcher{}).sameOrigin(request, test.absentOK); got != test.want {
			t.Errorf("sameOrigin(host %q, origin %q, absentOK %t) = %t", test.host, test.origin, test.absentOK, got)
		}
	}
}

func TestStartupWarnsOnlyForPlainHTTPBeyondLoopback(t *testing.T) {
	fixture := newCoreFixture(t)
	for _, test := range []struct {
		listen, publicURL string
		warn              bool
	}{
		{"", "", false}, {"127.0.0.1:0", "", false}, {"0.0.0.0:0", "", true},
		{"127.0.0.1:0", "https://example.com/teamup/", false}, {"127.0.0.1:0", "http://example.com/teamup/", true},
	} {
		listen, warn := test.listen, test.warn
		ctx, cancel := context.WithCancel(testBrowserContext())
		var output safeBuffer
		err := Run(ctx, testBootstrap(t, fixture.socketPath), Options{
			Listen: listen, PublicURL: test.publicURL, ShutdownTimeout: time.Second, Output: &output,
			OpenBrowser: func(context.Context, string) error { cancel(); return nil },
		})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(output.String(), "Warning:"); got != warn {
			t.Errorf("listen %q public %q warning = %t: %q", listen, test.publicURL, got, output.String())
		}
	}
}

// Stopping ends proxied event streams at once, so shutdown does not wait for
// its drain timeout while a tab's event stream is open.
func TestShutdownEndsProxiedEventStreams(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{ShutdownTimeout: 10 * time.Second})
	cookie, _ := signInBrowser(t, running)
	request, err := http.NewRequest(http.MethodGet, running.baseURL+"/api/v1/events?after_sequence=0&tab=0123456789abcdef0123456789abcdef&load="+testLoadID, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(cookie)
	request.Header.Set("Origin", running.origin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if line, err := bufio.NewReader(response.Body).ReadString('\n'); err != nil || line != "event: live.snapshot\n" {
		t.Fatalf("first event line = %q, %v", line, err)
	}
	started := time.Now()
	if err := running.instance.shutdown(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("shutdown waited %v for an open event stream", elapsed)
	}
}

func TestParsePublicURL(t *testing.T) {
	for raw, want := range map[string]publicURL{
		"https://Example.com/":            {scheme: "https", authority: "example.com:443", prefix: "/", text: "https://Example.com/"},
		"https://example.com/teamup/":     {scheme: "https", authority: "example.com:443", prefix: "/teamup/", text: "https://example.com/teamup/"},
		"http://box.lan:8080/a/b/":        {scheme: "http", authority: "box.lan:8080", prefix: "/a/b/", text: "http://box.lan:8080/a/b/"},
		"https://[::1]:8443/x/":           {scheme: "https", authority: "[::1]:8443", prefix: "/x/", text: "https://[::1]:8443/x/"},
		"https://example.com:443/teamup/": {scheme: "https", authority: "example.com:443", prefix: "/teamup/", text: "https://example.com:443/teamup/"},
	} {
		got, err := parsePublicURL(raw)
		if err != nil || got != want {
			t.Errorf("parsePublicURL(%q) = %+v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		"", "/teamup/", "example.com/teamup/", "ftp://example.com/", "https://example.com", "https://example.com/teamup",
		"https://user@example.com/", "https://example.com/?a=1", "https://example.com/?", "https://example.com/#x",
		"https://example.com/a%2Fb/", "https://example.com/%7Eme/", "https://example.com/a/../", "https://example.com/./",
		"https://example.com//", "https://example.com/a//b/", "https://example.com:/", "https://:443/", "https://example.com/a\\b/",
	} {
		if got, err := parsePublicURL(raw); err == nil {
			t.Errorf("parsePublicURL(%q) accepted: %+v", raw, got)
		}
	}
	if _, err := newLauncher(testBootstrap(t, "unused"), Options{PublicURL: "https://example.com/x"}); err == nil || !strings.Contains(err.Error(), "--public-url") {
		t.Fatalf("newLauncher with a bad public URL = %v", err)
	}
}

// Two projects behind one HTTPS path proxy: each sees only its public origin
// and prefix, its cookie is Secure and scoped to its own authenticated path,
// and neither project's credential or locator opens the other.
func TestTwoProjectsBehindHTTPSPathProxy(t *testing.T) {
	fixture := newCoreFixture(t)
	backends := map[string]*url.URL{}
	proxy := httptest.NewUnstartedServer(nil)
	proxy.Config.Handler = &httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) {
		for prefix, target := range backends {
			if strings.HasPrefix(request.In.URL.Path, prefix) {
				request.SetURL(target)
			}
		}
		request.Out.Host = request.In.Host // the proxy preserves Host and the whole path
	}}
	proxy.StartTLS()
	defer proxy.Close()
	publicOrigin := proxy.URL

	projects := map[string]runningLauncher{}
	for index, prefix := range []string{"/alpha/", "/beta/"} {
		bootstrap := testBootstrapFor(t, fixture.socketPath, fmt.Sprintf("prj_0000000000000000000000000%d", (index+1)*4))
		running := startTestLauncherFor(t, bootstrap, Options{Listen: "127.0.0.1:0", PublicURL: publicOrigin + prefix})
		backends[prefix] = &url.URL{Scheme: "http", Host: running.instance.listen}
		projects[prefix] = running
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := proxy.Client()
	client.Jar = jar
	do := func(method, target, origin, csrf, body string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		request, err := http.NewRequest(method, target, reader)
		if err != nil {
			t.Fatal(err)
		}
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		if csrf != "" {
			request.Header.Set("X-Teamup-CSRF", csrf)
		}
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response, data
	}

	tokens := map[string]string{}
	for prefix, running := range projects {
		if running.instance.publicAddress != publicOrigin+prefix || running.origin != publicOrigin {
			t.Fatalf("public address = %s", running.instance.publicAddress)
		}
		// Direct backend access under its own Host is refused.
		direct, err := http.Get("http://" + running.instance.listen + prefix + "entry")
		if err != nil {
			t.Fatal(err)
		}
		_ = direct.Body.Close()
		if direct.StatusCode != http.StatusMisdirectedRequest {
			t.Fatalf("direct backend entry = %s", direct.Status)
		}
		response, data := do(http.MethodGet, publicOrigin+prefix+"entry", "", "", "")
		if response.StatusCode != http.StatusOK || !strings.Contains(string(data), `"public_prefix":"`+prefix+`"`) {
			t.Fatalf("entry %s = %s %s", prefix, response.Status, data)
		}
		pair := fmt.Sprintf(`{"name":"Laptop","code":%q}`, currentPairingCode(running))
		if response, _ := do(http.MethodPost, publicOrigin+prefix+"pair", strings.Replace(publicOrigin, "https:", "http:", 1), "", pair); response.StatusCode != http.StatusForbidden {
			t.Fatalf("pair from the http origin = %s", response.Status)
		}
		response, data = do(http.MethodPost, publicOrigin+prefix+"pair", publicOrigin, "", pair)
		cookies := response.Cookies()
		if response.StatusCode != http.StatusOK || len(cookies) != 1 || !cookies[0].Secure || cookies[0].Path != running.instance.authenticatedPath ||
			!strings.HasPrefix(cookies[0].Path, prefix+"c/") || !strings.Contains(string(data), running.instance.authenticatedPath) {
			t.Fatalf("pair %s = %s %s %#v", prefix, response.Status, data, cookies)
		}
		authenticated := publicOrigin + running.instance.authenticatedPath
		response, data = do(http.MethodPost, authenticated+"browser-session:activate", publicOrigin, "", `{}`)
		var activation struct {
			CSRF string `json:"csrf_token"`
		}
		if response.StatusCode != http.StatusOK || json.Unmarshal(data, &activation) != nil || activation.CSRF == "" {
			t.Fatalf("activate %s = %s %s", prefix, response.Status, data)
		}
		tokens[prefix] = activation.CSRF
		if response, _ := do(http.MethodGet, authenticated+"app.js", "", "", ""); response.StatusCode != http.StatusOK {
			t.Fatalf("authenticated asset %s = %s", prefix, response.Status)
		}
		if response, data := do(http.MethodGet, authenticated+"api/v1/snapshot?tab="+testTabID+"&load="+testLoadID, "", "", ""); response.StatusCode != http.StatusOK {
			t.Fatalf("snapshot %s = %s %s", prefix, response.Status, data)
		}
		if response, _ := do(http.MethodPost, authenticated+"api/v1/session:use?tab="+testTabID+"&load="+testLoadID, publicOrigin, "", ""); response.StatusCode != http.StatusForbidden {
			t.Fatalf("write without CSRF %s = %s", prefix, response.Status)
		}
		if response, data := do(http.MethodPost, authenticated+"api/v1/session:use?tab="+testTabID+"&load="+testLoadID, publicOrigin, activation.CSRF, ""); response.StatusCode != http.StatusNoContent {
			t.Fatalf("write %s = %s %s", prefix, response.Status, data)
		}

		// The core event stream flows through the proxy.
		request, err := http.NewRequest(http.MethodGet, authenticated+"api/v1/events?after_sequence=0&tab=0123456789abcdef0123456789abcdef&load="+testLoadID, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", publicOrigin)
		stream, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(stream.Body).ReadString('\n')
		_ = stream.Body.Close()
		if err != nil || line != "event: live.snapshot\n" {
			t.Fatalf("events %s = %q, %v", prefix, line, err)
		}
	}

	alpha, beta := projects["/alpha/"], projects["/beta/"]
	for prefix, running := range projects {
		scope, _ := url.Parse(publicOrigin + running.instance.authenticatedPath)
		if sent := jar.Cookies(scope); len(sent) != 1 || sent[0].Name != running.instance.cookieName {
			t.Fatalf("cookies for %s = %#v", prefix, sent)
		}
	}
	// No credential reaches an entry, the other project's entry, or a
	// short entry on another port of the same host. (Cookies ignore ports:
	// that port is kept away from A only because it does not know N.)
	for _, outside := range []string{publicOrigin + "/", publicOrigin + "/alpha/", publicOrigin + "/beta/pair", "http://127.0.0.1:1/", "https://127.0.0.1:1/alpha/"} {
		scope, _ := url.Parse(outside)
		if sent := jar.Cookies(scope); len(sent) != 0 {
			t.Fatalf("cookies sent to %s = %#v", outside, sent)
		}
	}
	// Alpha's cookie, presented at beta's path, authenticates nothing.
	alphaScope, _ := url.Parse(publicOrigin + alpha.instance.authenticatedPath)
	alphaCookie := jar.Cookies(alphaScope)[0]
	request := browserRequest(t, http.MethodGet, publicOrigin+beta.instance.authenticatedPath+"browser-session", &http.Cookie{Name: beta.instance.cookieName, Value: alphaCookie.Value}, nil)
	response, err := proxy.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("alpha credential at beta = %s", response.Status)
	}
	// Alpha's CSRF token does not authorize beta writes.
	if response, _ := do(http.MethodPost, publicOrigin+beta.instance.authenticatedPath+"api/v1/session:use", publicOrigin, tokens["/alpha/"], ""); response.StatusCode != http.StatusForbidden {
		t.Fatalf("alpha CSRF at beta = %s", response.Status)
	}
}

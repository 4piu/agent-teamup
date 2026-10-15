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
	directory := t.TempDir()
	listener, err := net.Listen("unix", filepath.Join(directory, "core.sock"))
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
		if string(data) != `{"attach_human":true}` || request.Header.Get("Authorization") != "" {
			http.Error(writer, "bad bootstrap", http.StatusBadRequest)
			return
		}
		fixture.bootstraps.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(writer, `{"session_handle":%q,"session":{"expires_at":"2030-01-01T00:00:00Z"}}`, testCoreHandle)
	case request.Method == http.MethodPost && request.URL.Path == "/v1/session:heartbeat":
		if !fixture.authorized(request) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		fixture.heartbeats.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"session":{"expires_at":"2030-01-01T00:00:00Z"}}`)
	case request.Method == http.MethodPost && request.URL.Path == "/v1/activity":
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
		if !fixture.authorized(request) || request.Header.Get("Accept") != "text/event-stream" {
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
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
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
	t.Helper()
	root := t.TempDir()
	config := filepath.Join(root, ".teamup", "plugin-config", webUIPluginID, "active")
	return ClientBootstrap{
		ConfigPath:      &config,
		ProtocolVersion: supportedProtocolVersion,
		ProjectID:       "prj_00000000000000000000000000",
		ProjectRoot:     root,
		SocketPath:      socketPath,
		PluginID:        webUIPluginID,
	}
}

type runningLauncher struct {
	instance  *launcher
	baseURL   string
	origin    string
	secret    string
	serveDone <-chan error
}

func startTestLauncher(t *testing.T, fixture *coreFixture, options Options) runningLauncher {
	t.Helper()
	if options.HeartbeatInterval == 0 {
		options.HeartbeatInterval = time.Hour
	}
	if options.ShutdownTimeout == 0 {
		options.ShutdownTimeout = 100 * time.Millisecond
	}
	instance, err := newLauncher(testBootstrap(t, fixture.socketPath), options)
	if err != nil {
		t.Fatal(err)
	}
	launchURL, done, err := instance.start()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(launchURL)
	if err != nil {
		t.Fatal(err)
	}
	origin := parsed.Scheme + "://" + parsed.Host
	result := runningLauncher{instance: instance, baseURL: origin + strings.TrimSuffix(parsed.Path, "/"), origin: origin, secret: parsed.Fragment, serveDone: done}
	t.Cleanup(func() { _ = instance.shutdown() })
	return result
}

func bootstrapBrowser(t *testing.T, running runningLauncher) (*http.Cookie, string) {
	t.Helper()
	body := strings.NewReader(fmt.Sprintf(`{"secret":%q}`, running.secret))
	request, err := http.NewRequest(http.MethodPost, running.baseURL+"/bootstrap", body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", running.origin)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("bootstrap status = %s: %s", response.Status, data)
	}
	if len(response.Cookies()) != 1 {
		t.Fatalf("cookies = %#v", response.Cookies())
	}
	cookie := response.Cookies()[0]
	var document struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil || document.CSRF == "" {
		t.Fatalf("bootstrap response = %#v, %v", document, err)
	}
	return cookie, document.CSRF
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
	return request
}

func TestSecureBootstrapProxyAndReload(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	parsed, _ := url.Parse(running.origin)
	if parsed.Hostname() != "127.0.0.1" {
		t.Fatalf("listener host = %q", parsed.Hostname())
	}

	wrongHost := browserRequest(t, http.MethodGet, running.baseURL+"/", nil, nil)
	wrongHost.Host = "localhost"
	response, err := http.DefaultClient.Do(wrongHost)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusMisdirectedRequest || response.Header.Get("Content-Security-Policy") == "" || response.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("wrong-host response = %s, %#v", response.Status, response.Header)
	}
	_ = response.Body.Close()

	missingOrigin := browserRequest(t, http.MethodPost, running.baseURL+"/bootstrap", nil, strings.NewReader(fmt.Sprintf(`{"secret":%q}`, running.secret)))
	missingOrigin.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(missingOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusForbidden || fixture.bootstraps.Load() != 0 {
		t.Fatalf("missing-origin status = %s, bootstraps = %d", response.Status, fixture.bootstraps.Load())
	}
	_ = response.Body.Close()

	cookie, csrf := bootstrapBrowser(t, running)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != running.instance.browserPath+"/" || cookie.Domain != "" || cookie.Secure {
		t.Fatalf("cookie = %#v", cookie)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	launchScope, _ := url.Parse(running.baseURL + "/")
	hostileScope, _ := url.Parse(running.origin + "/unrelated-local-origin")
	jar.SetCookies(launchScope, []*http.Cookie{cookie})
	if sent := jar.Cookies(hostileScope); len(sent) != 0 {
		t.Fatalf("path-scoped browser credential leaked outside launch namespace: %#v", sent)
	}
	if fixture.bootstraps.Load() != 1 {
		t.Fatalf("bootstraps = %d", fixture.bootstraps.Load())
	}

	reload := browserRequest(t, http.MethodGet, running.baseURL+"/browser-session", cookie, nil)
	response, err = http.DefaultClient.Do(reload)
	if err != nil {
		t.Fatal(err)
	}
	reloadData, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !bytes.Contains(reloadData, []byte(csrf)) || bytes.Contains(reloadData, []byte(testCoreHandle)) || bytes.Contains(reloadData, []byte(fixture.socketPath)) {
		t.Fatalf("reload status/body = %s %q", response.Status, reloadData)
	}

	reuse := browserRequest(t, http.MethodPost, running.baseURL+"/bootstrap", nil, strings.NewReader(fmt.Sprintf(`{"secret":%q}`, running.secret)))
	reuse.Header.Set("Origin", running.origin)
	reuse.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(reuse)
	if err != nil {
		t.Fatal(err)
	}
	// The link signs in again without opening a second room session.
	if response.StatusCode != http.StatusOK || fixture.bootstraps.Load() != 1 {
		t.Fatalf("reuse status = %s, bootstraps = %d", response.Status, fixture.bootstraps.Load())
	}
	_ = response.Body.Close()

	snapshot := browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/snapshot", cookie, nil)
	response, err = http.DefaultClient.Do(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshotData, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || bytes.Contains(snapshotData, []byte(testCoreHandle)) || bytes.Contains(snapshotData, []byte(fixture.socketPath)) {
		t.Fatalf("snapshot status/body = %s %q", response.Status, snapshotData)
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
	cookie, csrf := bootstrapBrowser(t, running)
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
	running.instance.core.handle = ""
	running.instance.core.mu.Unlock()
	_ = fixture.server.Close()
	_ = fixture.listener.Close()
	response = send()
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadGateway || response.Header.Get("X-Teamup-Proxy-Admission") != "not-sent" || fixture.messages.Load() != 1 {
		t.Fatalf("pre-send failure status = %s, admission = %q, messages = %d", response.Status, response.Header.Get("X-Teamup-Proxy-Admission"), fixture.messages.Load())
	}
}

// Concurrent sign-ins with the link all succeed and share one room session.
func TestBootstrapSecretIsReusableUnderRace(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})

	const contenders = 12
	statuses := make(chan int, contenders)
	var group sync.WaitGroup
	for range contenders {
		group.Add(1)
		go func() {
			defer group.Done()
			request, err := http.NewRequest(http.MethodPost, running.baseURL+"/bootstrap",
				strings.NewReader(fmt.Sprintf(`{"secret":%q}`, running.secret)))
			if err != nil {
				statuses <- 0
				return
			}
			request.Header.Set("Origin", running.origin)
			request.Header.Set("Content-Type", "application/json")
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				statuses <- 0
				return
			}
			statuses <- response.StatusCode
			_ = response.Body.Close()
		}()
	}
	group.Wait()
	close(statuses)
	successes := 0
	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("race status = %d", status)
		}
		successes++
	}
	if successes != contenders || fixture.bootstraps.Load() != 1 {
		t.Fatalf("successes = %d, operator bootstraps = %d", successes, fixture.bootstraps.Load())
	}
}

func TestCoreSSEFlushes(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, _ := bootstrapBrowser(t, running)

	type stream struct {
		response *http.Response
		cancel   context.CancelFunc
	}
	open := func() stream {
		ctx, cancel := context.WithCancel(context.Background())
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, running.baseURL+"/api/v1/events?after_sequence=0", nil)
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

func TestBrowserPresenceSurvivesCoreOutage(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, _ := bootstrapBrowser(t, running)

	wrongOrigin := browserRequest(t, http.MethodGet, running.baseURL+"/browser-presence", cookie, nil)
	wrongOrigin.Header.Set("Origin", "http://127.0.0.1:1")
	response, err := http.DefaultClient.Do(wrongOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong-origin presence status = %s", response.Status)
	}
	_ = response.Body.Close()

	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, running.baseURL+"/browser-presence", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(cookie)
	request.Header.Set("Origin", running.origin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil || line != "event: browser.presence\n" {
		cancel()
		_ = response.Body.Close()
		t.Fatalf("first presence line = %q, %v", line, err)
	}
	if err := fixture.server.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	select {
	case <-running.instance.stop:
		t.Fatal("launcher stopped while a browser-presence stream remained open")
	default:
	}

	cancel()
	_ = response.Body.Close()
	time.Sleep(120 * time.Millisecond)
	select {
	case <-running.instance.stop:
		t.Fatal("launcher stopped on its own after its last tab closed")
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
	_, _ = bootstrapBrowser(t, running)
	stillRunning("after sign-in with no open stream")
}

func TestConcurrentLaunchersKeepIndependentBrowserSessions(t *testing.T) {
	fixture := newCoreFixture(t)
	first := startTestLauncher(t, fixture, Options{})
	second := startTestLauncher(t, fixture, Options{})
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	bootstrap := func(running runningLauncher) {
		body := strings.NewReader(fmt.Sprintf(`{"secret":%q}`, running.secret))
		request, requestErr := http.NewRequest(http.MethodPost, running.baseURL+"/bootstrap", body)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		request.Header.Set("Origin", running.origin)
		request.Header.Set("Content-Type", "application/json")
		response, requestErr := client.Do(request)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("bootstrap %s = %s", running.baseURL, response.Status)
		}
	}
	bootstrap(first)
	bootstrap(second)
	if first.instance.browserCookieName == second.instance.browserCookieName {
		t.Fatalf("concurrent cookie names both = %q", first.instance.browserCookieName)
	}
	for _, running := range []runningLauncher{first, second} {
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
	_, _ = bootstrapBrowser(t, running)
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
	ctx, cancel := context.WithCancel(context.Background())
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
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || len(parsed.Fragment) != 43 {
		t.Fatalf("injected opener target = %q, %v", openedURL, err)
	}
	if fixture.bootstraps.Load() != 0 {
		t.Fatalf("opener created operator session: %d", fixture.bootstraps.Load())
	}
}

func TestRunCancelsHungBrowserOpenerOnStop(t *testing.T) {
	fixture := newCoreFixture(t)
	openerStopped := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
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

func TestBrowserRouteAllowlist(t *testing.T) {
	for _, test := range []struct {
		method string
		path   string
		want   bool
	}{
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
		{http.MethodGet, "/v1/members/mem_1/inbox", true},
		{http.MethodGet, "/v1/members/mem_1/inbox/summary", true},
		{http.MethodGet, "/v1/members/mem_1/notices/ntc_1", true},
		{http.MethodGet, "/v1/members/mem_1/notices", false},
		{http.MethodGet, "/v1/members/mem_1/inbox/other", false},
		{http.MethodPost, "/v1/members/mem_1/inbox:acknowledge", true},
		{http.MethodPost, "/v1/activity", false},
		{http.MethodPost, "/v1/session:use", true},
		{http.MethodGet, "/v1/session:use", false},
		{http.MethodGet, "/v1/members/mem_1/inbox-cursor", false},
		{http.MethodPut, "/v1/members/mem_1/inbox-cursor", false},
		{http.MethodPost, "/v1/services/svc_1/commands", true},
		{http.MethodGet, "/v1/plugins", true},
		{http.MethodPut, "/v1/plugins/teamup.session-manager/enablement", true},
		{http.MethodPost, "/v1/plugins/teamup.session-manager:restart", true},
		{http.MethodGet, "/v1/services", true},
		{http.MethodGet, "/v1/service-commands/cmd_1", true},
		{http.MethodPost, "/v1/channels/chn_1:archive", true},
		{http.MethodPost, "/v1/channels/chn_1:delete", true},
		{http.MethodPost, "/v1/members/mem_1:restore", false},
		{http.MethodGet, "/v1/members/mem_1/delivery-fence", true},
		{http.MethodPost, "/v1/members/mem_1:fence-deliveries", true},
		{http.MethodPost, "/v1/members/mem_1:release-deliveries", true},
		{http.MethodPost, "/v1/members/mem_1:recover-deliveries", true},
		{http.MethodPost, "/v1/members/mem_1/queue:clear", false},
		{http.MethodPost, "/v1/managed/members/mem_1:fence-deliveries", false},
		{http.MethodPost, "/v1/session/delivery-inputs:start", false},
		{http.MethodPost, "/v1/delivery-inputs/inp_1:finish", false},
		{http.MethodPost, "/v1/service-commands/cmd_1:cancel", true},
		{http.MethodPost, "/v1/service-commands/cmd_1:report-result", false},
		{http.MethodPost, "/v1/service-commands:claim", false},
		{http.MethodPost, "/v1/deliveries/del_1:start", false},
		{http.MethodPost, "/v1/sessions/operator", false},
		{http.MethodDelete, "/v1/session", false},
		{http.MethodGet, "/v1/../control/status", false},
	} {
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
			core.handle = testCoreHandle
			core.httpClient.Transport = budgetTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				if request.Method != http.MethodPost || request.URL.Path != "/v1/activity" || request.Header.Get(intentHeader) != intentUse || request.Body != nil {
					t.Fatalf("unexpected core request: %s %s intent=%q body=%v", request.Method, request.URL.Path, request.Header.Get(intentHeader), request.Body)
				}
				return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: http.NoBody}, nil
			})
			instance := &launcher{core: core, stopped: context.Background(), browserCookieName: "test-cookie", browserCookie: "cookie", csrfToken: "csrf", signedIn: true}
			request := httptest.NewRequest(tc.method, origin+tc.route, nil)
			request.AddCookie(&http.Cookie{Name: "test-cookie", Value: "cookie"})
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
	core.handle = testCoreHandle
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
	instance := &launcher{core: core, stopped: context.Background(), browserCookieName: "test-cookie", browserCookie: "cookie", csrfToken: "csrf", signedIn: true}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/snapshot", ""},
		{http.MethodGet, "/api/v1/members/mem_1/inbox", ""},
		{http.MethodGet, "/api/v1/messages/msg_1", ""},
		{http.MethodPost, "/api/v1/messages", `{"priority":"priority"}`},
		{http.MethodPost, "/api/v1/members/mem_1/inbox:acknowledge", `{"ids":["ntc_1"]}`},
		{http.MethodPost, "/api/v1/session:use", ""},
		{http.MethodPut, "/api/v1/session/human-status", `{"state":"away","automatic":true}`},
	} {
		var body io.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		}
		request := httptest.NewRequest(tc.method, testOrigin+tc.path, body)
		request.AddCookie(&http.Cookie{Name: "test-cookie", Value: "cookie"})
		request.Header.Set("Origin", testOrigin)
		request.Header.Set("X-Teamup-CSRF", "csrf")
		recorder := httptest.NewRecorder()
		instance.proxyAPI(recorder, request, tc.path)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", tc.path, recorder.Code, recorder.Body.String())
		}
	}
	want := map[string]observed{
		"GET /v1/snapshot":                         {intent: intentPassive, bodiless: true},
		"GET /v1/members/mem_1/inbox":              {intent: intentPassive, bodiless: true},
		"GET /v1/messages/msg_1":                   {intent: intentPassive, bodiless: true},
		"POST /v1/messages":                        {intent: intentUse, body: `{"priority":"priority"}`},
		"POST /v1/members/mem_1/inbox:acknowledge": {intent: intentPassive, body: `{"ids":["ntc_1"]}`},
		"POST /v1/activity":                        {intent: intentUse, bodiless: true},
		"PUT /v1/session/human-status":             {intent: intentPassive, body: `{"state":"away","automatic":true}`},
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
	client.httpClient.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", fixture.socketPath)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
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
	client.handle = testCoreHandle
	client.httpClient.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, dial(syscall.EACCES)
	}}
	if err := client.close(context.Background()); err == nil {
		t.Fatal("a permission failure on close was treated as a clean close")
	}
}

func TestRunPrintsStartupAndSurvivesBrowserOpenFailure(t *testing.T) {
	fixture := newCoreFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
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
	link := regexp.MustCompile(`Sign-in link: (http://127\.0\.0\.1:(\d+)/\S+#\S{43})`).FindStringSubmatch(text)
	if !strings.Contains(text, "Teamup Web UI is listening on 127.0.0.1:") || link == nil ||
		!strings.Contains(text, "forward port "+link[2]) || !strings.Contains(text, "Ctrl-C") {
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
		listener, err := net.Listen("unix", fixture.socketPath)
		if err != nil {
			return err
		}
		server := &http.Server{Handler: http.HandlerFunc(fixture.handle)}
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() { _ = server.Close() })
		return nil
	}
	client := newCoreClient(fixture.socketPath, wake)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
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

	failing := newCoreClient(filepath.Join(t.TempDir(), "absent.sock"), func(context.Context) error { return errors.New("no core") })
	if err := failing.bootstrapOperator(ctx); err == nil || !strings.Contains(err.Error(), "wake the project server") {
		t.Fatalf("failed wake error = %v", err)
	}
}

// A connected tab is a use: it pulses activity at once and then on every
// interval; the session heartbeat stays passive; after the tab closes no
// further use is sent.
func TestLiveTabPulsesActivity(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{HeartbeatInterval: 10 * time.Millisecond, ActivityInterval: 20 * time.Millisecond})
	cookie, _ := bootstrapBrowser(t, running)
	time.Sleep(60 * time.Millisecond)
	if fixture.activities.Load() != 0 {
		t.Fatalf("activity sent with no tab connected: %d", fixture.activities.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, running.baseURL+"/browser-presence", nil)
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
	waitFor(t, time.Second, func() bool { return fixture.activities.Load() >= 3 })
	cancel()
	_ = response.Body.Close()
	waitFor(t, time.Second, func() bool { return !running.instance.tabLive() })
	settled := fixture.activities.Load()
	time.Sleep(80 * time.Millisecond)
	if fixture.activities.Load() > settled+1 {
		t.Fatalf("activity continued after the tab closed: %d -> %d", settled, fixture.activities.Load())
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
	absent := filepath.Join(t.TempDir(), "absent.sock")
	wakeCancelled := make(chan struct{})
	var wakes atomic.Int32
	client := newCoreClient(absent, func(ctx context.Context) error {
		wakes.Add(1)
		<-ctx.Done()
		close(wakeCancelled)
		return ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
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
	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := client.wakeOnce(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wake = %v", err)
	}
	closeContext, cancelClose := context.WithTimeout(context.Background(), time.Second)
	defer cancelClose()
	_ = client.close(closeContext)
	if err := client.wakeOnce(context.Background()); err == nil {
		t.Fatal("closed client woke the server")
	}
	if wakes.Load() != 1 {
		t.Fatalf("wakes = %d", wakes.Load())
	}
}

// bootstrapStatus posts the sign-in secret to the launcher with an explicit
// Host and Origin, as a browser on another name would.
func bootstrapStatus(t *testing.T, running runningLauncher, host, origin string) int {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, running.baseURL+"/bootstrap", strings.NewReader(fmt.Sprintf(`{"secret":%q}`, running.secret)))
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
	if !running.instance.anyHost || !strings.HasPrefix(running.baseURL, "http://127.0.0.1:"+port+"/") {
		t.Fatalf("wildcard launcher link = %s", running.baseURL)
	}
	if status := bootstrapStatus(t, running, "other.example:1", "http://other.example:1"); status != http.StatusMisdirectedRequest {
		t.Fatalf("wrong port status = %d", status)
	}
	if status := bootstrapStatus(t, running, "my-box.lan:"+port, "http://elsewhere.lan:"+port); status != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d", status)
	}
	if status := bootstrapStatus(t, running, "my-box.lan:"+port, "http://my-box.lan:"+port); status != http.StatusOK {
		t.Fatalf("same-origin sign-in by host name = %d", status)
	}
}

func TestListenSpecificAddressAcceptsOnlyItself(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{Listen: "127.0.0.1:0"})
	port := running.instance.port
	if status := bootstrapStatus(t, running, "localhost:"+port, "http://localhost:"+port); status != http.StatusMisdirectedRequest {
		t.Fatalf("unrequested host name status = %d", status)
	}
	named := startTestLauncher(t, fixture, Options{Listen: "localhost:0"})
	namedPort := named.instance.port
	if status := bootstrapStatus(t, named, "localhost:"+namedPort, "http://localhost:"+namedPort); status != http.StatusOK {
		t.Fatalf("requested host name status = %d", status)
	}
}

func TestListenRejectsMalformedAddress(t *testing.T) {
	fixture := newCoreFixture(t)
	instance, err := newLauncher(testBootstrap(t, fixture.socketPath), Options{Listen: "7326"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := instance.start(); err == nil || !strings.Contains(err.Error(), "HOST:PORT") {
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
		if got := sameOrigin(request, test.absentOK); got != test.want {
			t.Errorf("sameOrigin(host %q, origin %q, absentOK %t) = %t", test.host, test.origin, test.absentOK, got)
		}
	}
}

func TestStartupWarnsOnlyForNonLoopbackListen(t *testing.T) {
	fixture := newCoreFixture(t)
	for listen, warn := range map[string]bool{"": false, "127.0.0.1:0": false, "0.0.0.0:0": true} {
		ctx, cancel := context.WithCancel(context.Background())
		var output safeBuffer
		err := Run(ctx, testBootstrap(t, fixture.socketPath), Options{
			Listen: listen, ShutdownTimeout: time.Second, Output: &output,
			OpenBrowser: func(context.Context, string) error { cancel(); return nil },
		})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(output.String(), "Warning:"); got != warn {
			t.Errorf("listen %q warning = %t: %q", listen, got, output.String())
		}
	}
}

// Stopping ends proxied event streams at once, so shutdown does not wait for
// its drain timeout while a tab's event stream is open.
func TestShutdownEndsProxiedEventStreams(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{ShutdownTimeout: 10 * time.Second})
	cookie, _ := bootstrapBrowser(t, running)
	request, err := http.NewRequest(http.MethodGet, running.baseURL+"/api/v1/events?after_sequence=0", nil)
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

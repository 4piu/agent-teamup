package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testSentryDSN      = "https://abc123publickey@o1.ingest.example.test/42"
	testSentryEnvelope = `{"event_id":"0123","dsn":"` + testSentryDSN + `"}` + "\n" + `{"type":"event"}` + "\n" + `{"message":"CANARY-BODY-TEXT"}` + "\n"
)

// fakeIngest records what the launcher forwards and answers as told. Its
// transport sends every request to the fake, whatever host the DSN names.
type fakeIngest struct {
	mu       sync.Mutex
	requests []ingestRequest
	status   int
	hang     bool
	server   *httptest.Server
}

type ingestRequest struct {
	method, path, contentType, auth string
	body                            []byte
}

func newFakeIngest(t *testing.T) *fakeIngest {
	t.Helper()
	ingest := &fakeIngest{status: http.StatusOK}
	ingest.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		data, _ := io.ReadAll(request.Body)
		ingest.mu.Lock()
		ingest.requests = append(ingest.requests, ingestRequest{request.Method, request.URL.Path, request.Header.Get("Content-Type"), request.Header.Get("X-Sentry-Auth"), data})
		status, hang := ingest.status, ingest.hang
		ingest.mu.Unlock()
		if hang {
			<-request.Context().Done()
			return
		}
		if status == http.StatusFound {
			writer.Header().Set("Location", "/elsewhere")
		}
		writer.WriteHeader(status)
	}))
	t.Cleanup(ingest.server.Close)
	return ingest
}

func (ingest *fakeIngest) RoundTrip(request *http.Request) (*http.Response, error) {
	target := ingest.server.URL + request.URL.Path
	forward, err := http.NewRequestWithContext(request.Context(), request.Method, target, request.Body)
	if err != nil {
		return nil, err
	}
	forward.Header = request.Header.Clone()
	return http.DefaultTransport.RoundTrip(forward)
}

func (ingest *fakeIngest) seen() []ingestRequest {
	ingest.mu.Lock()
	defer ingest.mu.Unlock()
	return append([]ingestRequest(nil), ingest.requests...)
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

type logCapture struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (capture *logCapture) Write(p []byte) (int, error) {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return capture.data.Write(p)
}

func (capture *logCapture) lines() []string {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	text := strings.TrimSpace(capture.data.String())
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func captureLauncherLog(t *testing.T) *logCapture {
	t.Helper()
	capture := &logCapture{}
	previous := launcherLog
	launcherLog = capture
	t.Cleanup(func() { launcherLog = previous })
	return capture
}

// reportRunner is one launcher with a signed-in browser that has an open page.
type reportRunner struct {
	t       *testing.T
	fixture *coreFixture
	running runningLauncher
	cookie  *http.Cookie
}

func newReportRunner(t *testing.T, transport http.RoundTripper, dsn string) *reportRunner {
	t.Helper()
	t.Setenv(errorReportsDSNVariable, dsn)
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{ErrorReportsTransport: transport})
	cookie := pairTestBrowser(t, running, "Report browser")
	activateTestBrowser(t, running, cookie)
	return &reportRunner{t: t, fixture: fixture, running: running, cookie: cookie}
}

func (runner *reportRunner) post(body, contentType string, mutate ...func(*http.Request)) (int, string) {
	runner.t.Helper()
	request := browserRequest(runner.t, http.MethodPost, runner.running.baseURL+"/error-reports", runner.cookie, strings.NewReader(body))
	request.Header.Set("Origin", runner.running.origin)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	for _, change := range mutate {
		change(request)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		runner.t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(data)
}

func TestErrorReportsForwardsTheEnvelopeUnchanged(t *testing.T) {
	for _, contentType := range []string{"text/plain;charset=UTF-8", "application/x-sentry-envelope"} {
		t.Run(contentType, func(t *testing.T) {
			logs := captureLauncherLog(t)
			ingest := newFakeIngest(t)
			runner := newReportRunner(t, ingest, testSentryDSN)
			status, body := runner.post(testSentryEnvelope, contentType)
			if status != http.StatusAccepted || body != "" {
				t.Fatalf("status %d body %q", status, body)
			}
			seen := ingest.seen()
			if len(seen) != 1 || seen[0].method != http.MethodPost || seen[0].path != "/api/42/envelope/" || string(seen[0].body) != testSentryEnvelope ||
				seen[0].contentType != "application/x-sentry-envelope" || !strings.Contains(seen[0].auth, "sentry_key=abc123publickey") || !strings.Contains(seen[0].auth, "sentry_version=7") {
				t.Fatalf("forwarded %+v", seen)
			}
			if got := logs.lines(); len(got) != 0 {
				t.Fatalf("a 202 wrote log lines: %q", got)
			}
		})
	}
}

func TestErrorReportsGuardsAnswerEveryStatusAndLogOneLineWithoutTheBody(t *testing.T) {
	// The limit is pinned here, independent of the production constant.
	const oneMiB = 1 << 20
	head := `{"dsn":"` + testSentryDSN + `"}` + "\n"
	exact := head + strings.Repeat("x", oneMiB-len(head))
	big := head + strings.Repeat("x", oneMiB+1-len(head))
	cases := []struct {
		name        string
		address     string
		body        string
		contentType string
		status      int
	}{
		{"wrong dsn", testSentryDSN, strings.Replace(testSentryEnvelope, "/42", "/43", 1), "text/plain;charset=UTF-8", http.StatusForbidden},
		{"no dsn in the header", testSentryDSN, "{\"event_id\":\"1\"}\nCANARY-BODY-TEXT\n", "text/plain;charset=UTF-8", http.StatusForbidden},
		{"over 1 MiB", testSentryDSN, big, "text/plain;charset=UTF-8", http.StatusRequestEntityTooLarge},
		{"not an envelope", testSentryDSN, "CANARY-BODY-TEXT not json\n{}", "text/plain;charset=UTF-8", http.StatusBadRequest},
		{"first line is an array", testSentryDSN, "[\"CANARY-BODY-TEXT\"]\n", "text/plain;charset=UTF-8", http.StatusBadRequest},
		{"empty body", testSentryDSN, "", "text/plain;charset=UTF-8", http.StatusBadRequest},
		{"other content type", testSentryDSN, testSentryEnvelope, "application/json", http.StatusBadRequest},
		{"no content type", testSentryDSN, testSentryEnvelope, "", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLauncherLog(t)
			ingest := newFakeIngest(t)
			runner := newReportRunner(t, ingest, tc.address)
			status, body := runner.post(tc.body, tc.contentType)
			if status != tc.status || body != "" {
				t.Fatalf("status %d body %q, want %d with no body", status, body, tc.status)
			}
			if len(ingest.seen()) != 0 {
				t.Fatal("a refused report reached the ingest")
			}
			lines := logs.lines()
			if len(lines) != 1 || !strings.Contains(lines[0], strconv.Itoa(tc.status)) {
				t.Fatalf("log = %q", lines)
			}
			if strings.Contains(lines[0], "CANARY") || strings.Contains(lines[0], "abc123publickey") {
				t.Fatalf("the log line carries the report or the key: %q", lines[0])
			}
		})
	}
	t.Run("exactly 1 MiB is forwarded", func(t *testing.T) {
		ingest := newFakeIngest(t)
		runner := newReportRunner(t, ingest, testSentryDSN)
		if len(exact) != oneMiB || len(big) != oneMiB+1 {
			t.Fatalf("fixture lengths %d and %d", len(exact), len(big))
		}
		if status, _ := runner.post(exact, "text/plain;charset=UTF-8"); status != http.StatusAccepted || len(ingest.seen()) != 1 || len(ingest.seen()[0].body) != oneMiB {
			t.Fatalf("status %d forwarded %d", status, len(ingest.seen()))
		}
	})
}

func TestErrorReportsFailedForwardsAnswer502WithOneLogLine(t *testing.T) {
	cases := []struct {
		name      string
		transport func(*testing.T) (http.RoundTripper, *fakeIngest)
	}{
		{"unreachable ingest", func(*testing.T) (http.RoundTripper, *fakeIngest) { return failingTransport{}, nil }},
		{"ingest refuses", func(t *testing.T) (http.RoundTripper, *fakeIngest) {
			ingest := newFakeIngest(t)
			ingest.status = http.StatusForbidden
			return ingest, ingest
		}},
		{"ingest redirects", func(t *testing.T) (http.RoundTripper, *fakeIngest) {
			ingest := newFakeIngest(t)
			ingest.status = http.StatusFound
			return ingest, ingest
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLauncherLog(t)
			transport, ingest := tc.transport(t)
			runner := newReportRunner(t, transport, testSentryDSN)
			status, body := runner.post(testSentryEnvelope, "text/plain;charset=UTF-8")
			if status != http.StatusBadGateway || body != "" {
				t.Fatalf("status %d body %q", status, body)
			}
			if ingest != nil && len(ingest.seen()) != 1 {
				t.Fatalf("a failed forward was retried or redirected: %d requests", len(ingest.seen()))
			}
			lines := logs.lines()
			if len(lines) != 1 || !strings.Contains(lines[0], "502") || strings.Contains(lines[0], "CANARY") || strings.Contains(lines[0], "abc123publickey") {
				t.Fatalf("log = %q", lines)
			}
		})
	}
	t.Run("ingest does not answer in time", func(t *testing.T) {
		logs := captureLauncherLog(t)
		previous := errorReportsTimeout
		errorReportsTimeout = 150 * time.Millisecond
		t.Cleanup(func() { errorReportsTimeout = previous })
		ingest := newFakeIngest(t)
		ingest.hang = true
		runner := newReportRunner(t, ingest, testSentryDSN)
		started := time.Now()
		status, _ := runner.post(testSentryEnvelope, "text/plain;charset=UTF-8")
		if status != http.StatusBadGateway || time.Since(started) > 3*time.Second {
			t.Fatalf("status %d after %s", status, time.Since(started))
		}
		if lines := logs.lines(); len(lines) != 1 || !strings.Contains(lines[0], "502") {
			t.Fatalf("log = %q", lines)
		}
	})
}

func TestErrorReportsGoToTheBuiltInProjectUnlessTheVariableReplacesIt(t *testing.T) {
	builtin := `{"event_id":"1","dsn":"` + builtinErrorReportsDSN + `"}` + "\n{}\n"
	t.Run("built in", func(t *testing.T) {
		ingest := newFakeIngest(t)
		runner := newReportRunner(t, ingest, "")
		if status, _ := runner.post(builtin, "text/plain;charset=UTF-8"); status != http.StatusAccepted {
			t.Fatalf("built-in DSN: %d", status)
		}
		seen := ingest.seen()
		if len(seen) != 1 || seen[0].path != "/api/4512522669129728/envelope/" || !strings.Contains(seen[0].auth, "sentry_key=775199e165fb30931102962d19882b73") || string(seen[0].body) != builtin {
			t.Fatalf("forwarded %+v", seen)
		}
		if status, _ := runner.post(testSentryEnvelope, "text/plain;charset=UTF-8"); status != http.StatusForbidden {
			t.Fatalf("another DSN: %d", status)
		}
		if got := len(ingest.seen()); got != 1 {
			t.Fatalf("%d forwards", got)
		}
	})
	t.Run("variable", func(t *testing.T) {
		ingest := newFakeIngest(t)
		runner := newReportRunner(t, ingest, testSentryDSN)
		if status, _ := runner.post(builtin, "text/plain;charset=UTF-8"); status != http.StatusForbidden {
			t.Fatalf("built-in DSN while replaced: %d", status)
		}
		if status, _ := runner.post(testSentryEnvelope, "text/plain;charset=UTF-8"); status != http.StatusAccepted {
			t.Fatalf("replacing DSN: %d", status)
		}
		if seen := ingest.seen(); len(seen) != 1 || seen[0].path != "/api/42/envelope/" {
			t.Fatalf("forwarded %+v", seen)
		}
	})
}

func TestBrowserSessionCarriesTheLaunchersErrorReportsDSN(t *testing.T) {
	for _, tc := range []struct{ name, variable, want string }{{"built in", "", builtinErrorReportsDSN}, {"variable", testSentryDSN, testSentryDSN}} {
		t.Run(tc.name, func(t *testing.T) {
			runner := newReportRunner(t, newFakeIngest(t), tc.variable)
			request := browserRequest(t, http.MethodGet, runner.running.baseURL+"/browser-session", runner.cookie, nil)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var document map[string]any
			if err := json.NewDecoder(response.Body).Decode(&document); err != nil || response.StatusCode != http.StatusOK || document["error_reports_dsn"] != tc.want {
				t.Fatalf("status %d document %v err %v", response.StatusCode, document, err)
			}
		})
	}
}

func TestErrorReportsNeedATrustedSameOriginBrowser(t *testing.T) {
	logs := captureLauncherLog(t)
	ingest := newFakeIngest(t)
	runner := newReportRunner(t, ingest, testSentryDSN)
	noCookie := func(request *http.Request) { request.Header.Del("Cookie") }
	if status, _ := runner.post(testSentryEnvelope, "text/plain;charset=UTF-8", noCookie); status != http.StatusUnauthorized {
		t.Fatalf("no cookie: %d", status)
	}
	crossOrigin := func(request *http.Request) { request.Header.Set("Origin", "https://evil.example") }
	if status, _ := runner.post(testSentryEnvelope, "text/plain;charset=UTF-8", crossOrigin); status != http.StatusForbidden {
		t.Fatalf("other origin: %d", status)
	}
	noOrigin := func(request *http.Request) { request.Header.Del("Origin") }
	if status, _ := runner.post(testSentryEnvelope, "text/plain;charset=UTF-8", noOrigin); status != http.StatusForbidden {
		t.Fatalf("no origin: %d", status)
	}
	withQuery := func(request *http.Request) { request.URL.RawQuery = "x=1" }
	if status, _ := runner.post(testSentryEnvelope, "text/plain;charset=UTF-8", withQuery); status != http.StatusNotFound {
		t.Fatalf("with a query: %d", status)
	}
	get := browserRequest(t, http.MethodGet, runner.running.baseURL+"/error-reports", runner.cookie, nil)
	response, err := http.DefaultClient.Do(get)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("GET: %d", response.StatusCode)
	}
	if len(ingest.seen()) != 0 {
		t.Fatal("an unauthenticated report reached the ingest")
	}
	_ = logs
}

func TestSentryTarget(t *testing.T) {
	endpoint, key, ok := sentryTarget("https://k1@o1.ingest.sentry.io/4506")
	if !ok || endpoint != "https://o1.ingest.sentry.io/api/4506/envelope/" || key != "k1" {
		t.Fatalf("%q %q %v", endpoint, key, ok)
	}
	for _, bad := range []string{"", "http://k@h/1", "https://h/1", "https://k@h/", "https://k@h/x"} {
		if _, _, ok := sentryTarget(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

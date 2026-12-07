package webui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// eventProxyCore is a minimal room for the event proxy tests: it answers the operator
// bootstrap and heartbeat, and then either holds /v1/events open after its
// headers with no body (a quiet room and a valid cursor) or refuses
// with the room's own error document.
type eventProxyCore struct {
	socketPath     string
	refuseWith     atomic.Value // func(http.ResponseWriter) for every route but the heartbeat
	allowBootstrap atomic.Bool
}

func newEventProxyCore(t *testing.T) *eventProxyCore {
	t.Helper()
	listener, err := listenTestCore(testCoreSocketPath(t))
	if err != nil {
		t.Fatal(err)
	}
	core := &eventProxyCore{socketPath: listener.Addr().String()}
	server := &http.Server{Handler: http.HandlerFunc(core.handle)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); _ = listener.Close() })
	return core
}

func (core *eventProxyCore) handle(writer http.ResponseWriter, request *http.Request) {
	if refuse, _ := core.refuseWith.Load().(func(http.ResponseWriter)); refuse != nil && request.URL.Path != "/v1/session:heartbeat" && !(core.allowBootstrap.Load() && request.URL.Path == "/v1/sessions/operator") {
		refuse(writer)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	switch {
	case request.Method == http.MethodPost && request.URL.Path == "/v1/sessions/operator":
		writer.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(writer, `{"session_handle":"`+testCoreHandle+`","session":{"expires_at":"2030-01-01T00:00:00Z"}}`)
	case request.URL.Path == "/v1/session:heartbeat":
		_, _ = io.WriteString(writer, `{"session":{"expires_at":"2030-01-01T00:00:00Z"}}`)
	case request.URL.Path == "/v1/events":
		// A valid cursor in a quiet room: headers at once, then nothing.
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		writer.(http.Flusher).Flush()
		<-request.Context().Done()
	default:
		http.NotFound(writer, request)
	}
}

func eventProxyRoomError(status int, code, message string) func(http.ResponseWriter) {
	return func(writer http.ResponseWriter) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(status)
		_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{"code": code, "message": message, "details": map[string]any{}}})
	}
}

const w6EventsPath = "/api/v1/events?after_sequence=7&tab=0123456789abcdef0123456789abcdef"

func getEventProxy(t *testing.T, running runningLauncher, cookie *http.Cookie, path string, within time.Duration) (*http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	t.Cleanup(cancel)
	request := browserRequest(t, http.MethodGet, running.baseURL+path, cookie, nil)
	request = request.WithContext(ctx)
	request.Header.Set("Origin", running.origin)
	return http.DefaultClient.Do(request)
}

// the browser gets the stream's headers when the room opens it, not when
// the first body byte arrives; EventSource only fires onopen on headers.
func TestQuietValidCursorStreamHeadersReachTheBrowserPromptly(t *testing.T) {
	core := newEventProxyCore(t)
	running := startTestLauncherFor(t, testBootstrap(t, core.socketPath), Options{})
	cookie, _ := signInBrowser(t, running)

	response, err := getEventProxy(t, running, cookie, w6EventsPath, time.Second)
	if err != nil {
		t.Fatalf("no response headers within 1 s of a quiet valid-cursor stream opening: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, content type %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
}

// the room's refusal reaches the page with its own status and code, so the
// page can show the Reload banner instead of staying at Connecting….
func TestRoomRefusalsReachTheBrowserWithTheirCodes(t *testing.T) {
	for name, test := range map[string]struct {
		status  int
		code    string
		message string
		path    string
	}{
		"teamup_updated on the event stream": {http.StatusConflict, "teamup_updated", "Teamup was updated. Restart this app to reconnect.", w6EventsPath},
		"teamup_updated on a read":           {http.StatusConflict, "teamup_updated", "Teamup was updated. Restart this app to reconnect.", "/api/v1/snapshot"},
		"replaced on a room request":         {http.StatusUnauthorized, "replaced", "another connection took over this member", "/api/v1/snapshot"},
	} {
		t.Run(name, func(t *testing.T) {
			core := newEventProxyCore(t)
			core.refuseWith.Store(eventProxyRoomError(test.status, test.code, test.message))
			core.allowBootstrap.Store(test.code == "replaced")
			running := startTestLauncherFor(t, testBootstrap(t, core.socketPath), Options{})
			cookie, _ := signInBrowser(t, running)

			response, err := getEventProxy(t, running, cookie, test.path, time.Second)
			if err != nil {
				t.Fatalf("no answer within 1 s: %v", err)
			}
			defer response.Body.Close()
			var document struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
				t.Fatalf("refusal body is not the room's error document (status %d): %v", response.StatusCode, err)
			}
			if response.StatusCode != test.status || document.Error.Code != test.code {
				t.Fatalf("status %d code %q, want %d %q", response.StatusCode, document.Error.Code, test.status, test.code)
			}
		})
	}
}

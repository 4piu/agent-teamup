package webui

import (
	"net/http"
	"testing"
	"time"
)

func TestWorkerConversationBrowserRoute(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodHead} {
		sse, allowed := browserRouteAllowed(method, "/v1/workers/mem_a/conversation", "")
		if sse || allowed != (method == http.MethodGet) {
			t.Errorf("%s: sse=%v allowed=%v", method, sse, allowed)
		}
	}
	for _, route := range []string{"/v1/workers/mem_a/conversation/extra", "/v1/workers//conversation", "/v1/hosts/self/conversation-reads"} {
		if _, allowed := browserRouteAllowed(http.MethodGet, route, ""); allowed {
			t.Errorf("allowed %s", route)
		}
	}
}

// The browser proxy must keep waiting beyond the relay's ten-second answer
// deadline. Exercise the proxy's actual upstream client, with a quiet room.
func TestWorkerConversationProxyWait(t *testing.T) {
	core := newEventProxyCore(t)
	running := startTestLauncherFor(t, testBootstrap(t, core.socketPath), Options{})
	cookie, _ := signInBrowser(t, running)
	core.allowBootstrap.Store(true)
	core.refuseWith.Store(func(writer http.ResponseWriter) {
		time.Sleep(12 * time.Second)
		eventProxyRoomError(http.StatusGatewayTimeout, "host_no_answer", "Ada's machine didn't answer in time. Try again.")(writer)
	})
	started := time.Now()
	response, err := getEventProxy(t, running, cookie, "/api/v1/workers/mem_a/conversation?before=c%3A100", 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("status %d", response.StatusCode)
	}
	if time.Since(started) < 12*time.Second {
		t.Fatal("proxy ended the read before 12 seconds")
	}
}

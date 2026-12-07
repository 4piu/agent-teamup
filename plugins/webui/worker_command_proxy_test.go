package webui

import (
	"io"
	"net/http"
	"testing"
)

func TestWorkerProxyRoutes(t *testing.T) {
	for _, route := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/v1/workers", true}, {"GET", "/v1/hosts", true},
		{"POST", "/v1/hosts/svc_a/candidates:refresh", true}, {"GET", "/v1/hosts/svc_a/candidates:refresh", false},
		{"POST", "/v1/hosts/svc_a/candidates", false}, {"POST", "/v1/hosts/candidates:refresh", false},
		{"GET", "/v1/workers/open-commands", true},
		{"POST", "/v1/workers/open-commands", false},
		{"GET", "/v1/workers/open-commands/extra", false},
		{"GET", "/v1/workers/mem_a/commands", true}, {"POST", "/v1/workers/mem_a/commands", true},
		{"GET", "/v1/workers/mem_a/commands/wcmd_a", true},
		{"GET", "/v1/workers/mem_a", false}, {"POST", "/v1/workers/mem_a/commands/wcmd_a", false},
		{"GET", "/v1/services", false}, {"GET", "/v1/services/svc_a", false}, {"POST", "/v1/services/svc_a/commands", false},
		{"GET", "/v1/service-commands", false}, {"GET", "/v1/service-commands/cmd_a", false}, {"POST", "/v1/service-commands/cmd_a:cancel", false},
		{"GET", "/v1/members/mem_a/delivery-fence", false}, {"GET", "/v1/members/mem_a/room-actions", false},
		{"POST", "/v1/members/mem_a:fence-deliveries", false}, {"POST", "/v1/members/mem_a:release-deliveries", false}, {"POST", "/v1/members/mem_a:recover-deliveries", false},
	} {
		t.Run(route.method+route.path, func(t *testing.T) {
			_, got := browserRouteAllowed(route.method, route.path, "")
			if got != route.want {
				t.Errorf("allowed = %v, want %v", got, route.want)
			}
		})
	}
}

func TestOpenWorkerCommandsBrowserProxy(t *testing.T) {
	fixture := newCoreFixture(t)
	original := fixture.server.Handler
	const body = `{"commands":[],"has_more":false}`
	fixture.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/workers/open-commands" {
			original.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet || !fixture.authorized(r) || r.URL.Query().Get("limit") != "1" || r.URL.Query().Get("before") != "wcmd_test" || r.URL.Query().Has("tab") || r.URL.Query().Has("load") {
			http.Error(w, "unexpected proxied request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
	running := startTestLauncher(t, fixture, Options{})
	cookie, _ := signInBrowser(t, running)
	request := browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/workers/open-commands?limit=1&before=wcmd_test", cookie, nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || string(data) != body {
		t.Fatalf("open commands = %s %q", response.Status, data)
	}
}

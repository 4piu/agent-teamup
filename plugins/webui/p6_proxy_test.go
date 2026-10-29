package webui

import "testing"

func TestP6WorkerProxyRoutes(t *testing.T) {
	for _, route := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/v1/workers", true}, {"GET", "/v1/hosts", true},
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

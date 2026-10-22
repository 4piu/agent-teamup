package codex

import "testing"

func TestQuotaCompactCallsNativeAppServerMethodOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{{"supported", 0}, {"unsupported", -32601}} {
		t.Run(tc.name, func(t *testing.T) {
			code := tc.code
			controller, transport := historyController(t, func(method string, params map[string]any) (any, int, string) {
				if method != "thread/compact/start" || params["threadId"] != historyThread {
					t.Fatalf("request=%s %+v", method, params)
				}
				return map[string]any{}, code, "method not found"
			})
			_, err := controller.Compact(testContext(t), historyThread)
			if code == 0 && err != nil {
				t.Fatal(err)
			}
			if code != 0 {
				native, ok := AsControllerError(err)
				if !ok || native.Code != code {
					t.Fatalf("unsupported=%v", err)
				}
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			if len(transport.methods) != 1 {
				t.Fatalf("retried compaction: %v", transport.methods)
			}
		})
	}
}

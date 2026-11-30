package conformance

import (
	"net/http"
	"testing"
)

func TestAT400ErrorReportsConfig(t *testing.T) {
	h := newConformanceHarness(t)
	api := h.api(t, h.project(t, "error-reports"))
	status, op := api.request(http.MethodPost, "/v1/sessions/operator", map[string]any{"attach_human": true, "connector_protocol": 1}, "")
	if status != http.StatusCreated {
		t.Fatalf("operator: %d %#v", status, op)
	}
	handle := op["session_handle"].(string)
	get := func() map[string]any {
		t.Helper()
		status, doc := api.request(http.MethodGet, "/v1/config", nil, handle)
		if status != http.StatusOK {
			t.Fatalf("GET config: %d %#v", status, doc)
		}
		return doc
	}
	const key = "error_reports_address"
	check := func(doc map[string]any, want string) {
		t.Helper()
		for _, raw := range doc["entries"].([]any) {
			entry := raw.(map[string]any)
			if entry["key"] != key {
				continue
			}
			for field, value := range map[string]any{
				"saved": want, "running": want, "default": "",
				"label": "Send error reports to", "group": "error_reports", "unit": "text",
				"start_only": false, "applies_at_next_start": false,
			} {
				if entry[field] != value {
					t.Errorf("config %s.%s = %#v, want %#v", key, field, entry[field], value)
				}
			}
			return
		}
		t.Errorf("GET /v1/config omitted %s", key)
	}
	check(get(), "")
	for _, value := range []string{"https://at400-fake-public-key@ingest.invalid/400", ""} {
		status, result := api.request(http.MethodPut, "/v1/config/settings", map[string]any{
			"expected_revision": get()["revision"], "values": map[string]string{key: value},
		}, handle)
		if status != http.StatusOK {
			t.Errorf("write error_reports section: %d %#v", status, result)
			continue
		}
		check(get(), value)
	}
}

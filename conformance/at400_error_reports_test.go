//go:build linux

package conformance

import (
	"net/http"
	"testing"
)

func TestAT402ErrorReportsConfigRemoved(t *testing.T) {
	h := newConformanceHarness(t)
	api := h.api(t, h.project(t, "error-reports"))
	status, op := api.request(http.MethodPost, "/v1/sessions/operator", map[string]any{"attach_human": true, "connector_protocol": 1}, "")
	if status != http.StatusCreated {
		t.Fatalf("operator: %d %#v", status, op)
	}
	handle := op["session_handle"].(string)
	status, doc := api.request(http.MethodGet, "/v1/config", nil, handle)
	if status != http.StatusOK {
		t.Fatalf("GET config: %d %#v", status, doc)
	}
	entries, ok := doc["entries"].([]any)
	if !ok || len(entries) == 0 {
		t.Fatalf("GET /v1/config entries missing or empty: %#v", doc["entries"])
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("GET /v1/config entry is not an object: %#v", raw)
		}
		if entry["key"] == "error_reports_address" {
			t.Error("GET /v1/config still exposes the error_reports_address setting")
		}
		if entry["group"] == "error_reports" {
			t.Errorf("GET /v1/config still exposes the error_reports group on entry %v", entry["key"])
		}
	}
}

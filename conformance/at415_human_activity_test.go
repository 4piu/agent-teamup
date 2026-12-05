//go:build linux

package conformance

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
)

func TestAT415HumanActivityAndStatusFields(t *testing.T) {
	h := newConformanceHarness(t)
	api := h.api(t, h.project(t, "human-activity"))
	code, operator := api.request(http.MethodPost, "/v1/sessions/operator", map[string]any{
		"attach_human": true, "connector_protocol": connectorprotocol.Current(),
	}, "")
	handle, _ := operator["session_handle"].(string)
	if code != http.StatusCreated || handle == "" {
		t.Fatalf("operator bootstrap = %d %#v", code, operator)
	}

	code, doc := api.request(http.MethodPost, "/v1/session/human-activity", nil, handle)
	if code != http.StatusNoContent || len(doc) != 0 {
		t.Fatalf("report human activity = %d %#v", code, doc)
	}
	for _, tc := range []struct {
		fields  map[string]any
		message string
	}{
		{map[string]any{"state": "away", "automatic": true}, "idle_minutes is required for an automatic away"},
		{map[string]any{"state": "available", "automatic": true, "idle_minutes": 5}, "idle_minutes is only for an automatic away"},
	} {
		code, doc := api.request(http.MethodPut, "/v1/session/human-status", tc.fields, handle)
		failure, _ := doc["error"].(map[string]any)
		if code != http.StatusBadRequest || failure["code"] != "invalid_request" || failure["message"] != tc.message {
			t.Errorf("human status with %#v = %d %#v", tc.fields, code, doc)
		}
	}
	code, doc = api.request(http.MethodPut, "/v1/session/human-status", map[string]any{
		"state": "away", "automatic": true, "idle_minutes": 10,
	}, handle)
	retryNumber, _ := doc["retry_after_ms"].(json.Number)
	retryAfterMS, err := retryNumber.Int64()
	if code != http.StatusConflict || doc["error"] != "active_elsewhere" || err != nil || retryAfterMS <= 0 || retryAfterMS > 600000 {
		t.Fatalf("automatic away refusal = %d %#v", code, doc)
	}
}

//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func externalSetSendWait(t *testing.T, project string, milliseconds int) {
	t.Helper()
	path := filepath.Join(project, ".teamup", "config.json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err = json.Unmarshal(body, &config); err != nil {
		t.Fatal(err)
	}
	config["send_wait_timeout_ms"] = milliseconds
	body, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The fixture captures a deferred whole input, not an independently started
// delivery row. Tests complete that same captured input with exact evidence.
func externalClaimBacklog(t *testing.T, client *externalAPIClient, handle, key string) (string, int64) {
	t.Helper()
	code, body := client.request(t, http.MethodPost, "/v1/session/delivery-inputs:start", `{"kind":"backlog"}`, handle, map[string]string{"Idempotency-Key": key})
	var result struct {
		Input struct {
			ID            string `json:"id"`
			Revision      int64  `json:"revision"`
			State         string `json:"state"`
			DeliveryCount int    `json:"delivery_count"`
		} `json:"input"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &result) != nil || result.Input.ID == "" || result.Input.State != "executing" || result.Input.DeliveryCount != 1 {
		t.Fatalf("capture exact deferred input status=%d body=%s", code, body)
	}
	return result.Input.ID, result.Input.Revision
}

func externalFinishInput(t *testing.T, client *externalAPIClient, handle, inputID string, revision int64, outcome, boundary, reasonCode, summary string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{"expected_revision": revision, "outcome": outcome, "boundary": boundary, "reason": map[string]string{"code": reasonCode, "summary": summary}, "priority_result": nil, "native_correlation": nil})
	if err != nil {
		t.Fatal(err)
	}
	code, result := client.request(t, http.MethodPost, fmt.Sprintf("/v1/delivery-inputs/%s:finish", inputID), string(body), handle, nil)
	if code != http.StatusOK {
		t.Fatalf("finish captured input status=%d body=%s", code, result)
	}
	return result
}

func externalDeliveryReason(delivery map[string]any) string {
	reason, _ := delivery["reason"].(map[string]any)
	code, _ := reason["code"].(string)
	return code
}

func externalAssertDeliveryPrompt(t *testing.T, client *externalAPIClient, reader, deliveryID, prompt string) {
	t.Helper()
	code, body := client.request(t, http.MethodGet, "/v1/deliveries/"+deliveryID, "", reader, nil)
	var delivery struct {
		MessageID string `json:"message_id"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &delivery) != nil || delivery.MessageID == "" || !strings.Contains(prompt, "[Teamup message "+delivery.MessageID+"]") || strings.Count(prompt, "[Teamup message ") != 1 {
		t.Fatalf("input did not contain exactly the intended original message: status=%d body=%s prompt=%s", code, body, prompt)
	}
}

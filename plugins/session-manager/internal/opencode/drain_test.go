package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestManagedDrainUsesExistingPrivateRPCAndRequiresExactAcknowledgement(t *testing.T) {
	const sessionID = "ses_0123456789abcdefghijklmnop"
	for _, body := range []string{
		`{"output":{"drained":true,"native_subject":"` + sessionID + `"}}`,
		`{"output":{"drained":false,"native_subject":"` + sessionID + `"}}`,
		`{"output":{"drained":true,"native_subject":"ses_another0123456789"}}`,
		`{"output":{}}`,
	} {
		t.Run(body, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests++
				var payload struct {
					Input map[string]string `json:"input"`
				}
				if request.Method != http.MethodPost || request.URL.Path != "/api/rpc/teamup/drain" || json.NewDecoder(request.Body).Decode(&payload) != nil || payload.Input["token"] != "manager" || payload.Input["session_id"] != sessionID || request.URL.Query().Get("location[directory]") != "/tmp/work" {
					t.Errorf("unexpected private drain request: %v %+v", request, payload)
				}
				writer.Header().Set("Content-Type", "application/json")
				_, _ = writer.Write([]byte(body))
			}))
			defer server.Close()
			base, _ := url.Parse(server.URL)
			controller := &Controller{workspace: "/tmp/work", baseURL: base, password: "secret", managerToken: "manager", client: server.Client()}
			err := controller.DrainManaged(context.Background(), sessionID)
			if (err == nil) != (body == `{"output":{"drained":true,"native_subject":"`+sessionID+`"}}`) {
				t.Fatalf("drain=%v body=%s", err, body)
			}
			if err := controller.DrainManaged(context.Background(), "not-a-session"); err == nil || requests != 1 {
				t.Fatalf("invalid ID reached native RPC: requests=%d err=%v", requests, err)
			}
		})
	}
}

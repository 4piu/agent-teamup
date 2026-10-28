package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestOperatorHumanKeyPair(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	for _, suffix := range []string{``, `,"client":"wcl_a","tab":"` + strings.Repeat("a", 32) + `"`} {
		response := f.rawRequest(http.MethodPost, "/v1/sessions/operator", `{"attach_human":true,"connector_protocol":1`+suffix+`}`, "", nil)
		if response.Code != http.StatusCreated {
			t.Fatalf("valid pair %s: %d %s", suffix, response.Code, response.Body.String())
		}
	}
	for _, suffix := range []string{`,"client":"wcl_a"`, `,"tab":"` + strings.Repeat("a", 32) + `"`, `,"client":null,"tab":"` + strings.Repeat("a", 32) + `"`, `,"client":"","tab":"` + strings.Repeat("a", 32) + `"`, `,"client":"wcl_a","tab":"bad"`, `,"client":"wcl_a","tab":null`} {
		r := f.rawRequest(http.MethodPost, "/v1/sessions/operator", `{"attach_human":true,"connector_protocol":1`+suffix+`}`, "", nil)
		if r.Code != 400 {
			t.Fatalf("malformed pair %s: %d %s", suffix, r.Code, r.Body.String())
		}
	}
	body := `{"attach_human":true,"connector_protocol":1,"client":"wcl_a","tab":"` + strings.Repeat("b", 32) + `"}`
	first := f.rawRequest(http.MethodPost, "/v1/sessions/operator", body, "", nil)
	var doc struct {
		SessionHandle string `json:"session_handle"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	second := f.rawRequest(http.MethodPost, "/v1/sessions/operator", body, "", nil)
	if second.Code != 201 {
		t.Fatal(second.Body.String())
	}
	old := f.request(http.MethodPost, "/v1/session:heartbeat", "", doc.SessionHandle, nil)
	if old.Code != 401 || !strings.Contains(old.Body.String(), `"code":"replaced"`) {
		t.Fatalf("old: %d %s", old.Code, old.Body.String())
	}
}

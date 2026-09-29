package httpapi

import (
	"context"
	"net/http"
	"testing"
)

func TestAgentBootstrapIdentityValidation(t *testing.T) {
	request := AgentBootstrapRequest{AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1"}
	if err := ValidateAgentBootstrapIdentity(request); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*AgentBootstrapRequest){
		"empty adapter":   func(value *AgentBootstrapRequest) { value.AdapterID = "" },
		"wildcard":        func(value *AgentBootstrapRequest) { value.AdapterID = "teamup.*" },
		"mixed case":      func(value *AgentBootstrapRequest) { value.AdapterID = "Teamup.Codex" },
		"empty segment":   func(value *AgentBootstrapRequest) { value.SubjectNamespace = "codex//thread" },
		"invalid version": func(value *AgentBootstrapRequest) { value.AdapterVersion = "1.*" },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := request
			mutate(&invalid)
			if err := ValidateAgentBootstrapIdentity(invalid); err == nil {
				t.Fatal("invalid connector identity accepted")
			}
		})
	}
}

func TestAgentBootstrapRejectsMalformedIdentityBeforeAdmission(t *testing.T) {
	called := false
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error {
		called = true
		return nil
	}))
	response := fixture.request(http.MethodPost, "/v1/sessions/agent",
		`{"adapter_id":"teamup.*","adapter_version":"1","subject_namespace":"codex/thread-v1","subject_value":"123e4567-e89b-12d3-a456-426614174000","display_name":"Codex"}`, "", nil)
	if response.Code != http.StatusBadRequest || called {
		t.Fatalf("status=%d admitted=%v body=%s", response.Code, called, response.Body.String())
	}
}

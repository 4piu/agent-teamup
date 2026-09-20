package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestAgentBootstrapAllowlistDefaultsDenyAndMatchesExactTriple(t *testing.T) {
	empty, err := NewAgentBootstrapAllowlist(nil)
	if err != nil {
		t.Fatal(err)
	}
	request := AgentBootstrapRequest{
		AdapterID: "teamup.codex", AdapterVersion: "1",
		SubjectNamespace: "codex/thread-v1", SubjectValue: "thread-one",
	}
	if err := empty.AuthorizeAgentBootstrap(context.Background(), request); !errors.Is(err, chat.ErrForbidden) {
		t.Fatalf("empty allowlist authorization = %v", err)
	}

	policy, err := NewAgentBootstrapAllowlist([]AgentAdapterPermission{{
		AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.AuthorizeAgentBootstrap(context.Background(), request); err != nil {
		t.Fatalf("exact authorization = %v", err)
	}
	request.SubjectValue = "another-thread"
	if err := policy.AuthorizeAgentBootstrap(context.Background(), request); err != nil {
		t.Fatalf("subject value was incorrectly treated as a configured secret: %v", err)
	}

	for name, mutate := range map[string]func(*AgentBootstrapRequest){
		"adapter ID":        func(value *AgentBootstrapRequest) { value.AdapterID = "teamup" },
		"adapter version":   func(value *AgentBootstrapRequest) { value.AdapterVersion = "2" },
		"subject namespace": func(value *AgentBootstrapRequest) { value.SubjectNamespace = "codex" },
	} {
		t.Run(name, func(t *testing.T) {
			mismatch := request
			mutate(&mismatch)
			if err := policy.AuthorizeAgentBootstrap(context.Background(), mismatch); !errors.Is(err, chat.ErrForbidden) {
				t.Fatalf("mismatch authorization = %v", err)
			}
		})
	}
}

func TestAgentBootstrapAllowlistEnforcesHTTPBootstrap(t *testing.T) {
	policy, err := NewAgentBootstrapAllowlist([]AgentAdapterPermission{{
		AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	fixture := newAPIFixture(t, policy)
	body := `{"adapter_id":"teamup.codex","adapter_version":"1","subject_namespace":"codex/thread-v1","subject_value":"123e4567-e89b-12d3-a456-426614174000","display_name":"Codex"}`
	allowed := fixture.request(http.MethodPost, "/v1/sessions/agent", body, "", nil)
	if allowed.Code != http.StatusCreated {
		t.Fatalf("allowed status=%d body=%s", allowed.Code, allowed.Body.String())
	}
	if bytes.Contains(allowed.Body.Bytes(), []byte("subject_value")) {
		t.Fatalf("bootstrap response exposed configured continuity data: %s", allowed.Body.String())
	}
	mismatch := fixture.request(http.MethodPost, "/v1/sessions/agent",
		`{"adapter_id":"teamup.codex","adapter_version":"2","subject_namespace":"codex/thread-v1","subject_value":"other","display_name":"Codex"}`, "", nil)
	if mismatch.Code != http.StatusForbidden {
		t.Fatalf("mismatch status=%d body=%s", mismatch.Code, mismatch.Body.String())
	}
}

func TestAgentBootstrapAllowlistRejectsMalformedAndDuplicateEntries(t *testing.T) {
	valid := AgentAdapterPermission{AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1"}
	tests := []AgentAdapterPermission{
		{AdapterID: "", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1"},
		{AdapterID: "teamup.*", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1"},
		{AdapterID: "teamup.codex", AdapterVersion: "1.*", SubjectNamespace: "codex/thread-v1"},
		{AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/*"},
		{AdapterID: "teamup..codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1"},
		{AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex//thread-v1"},
		{AdapterID: "Teamup.Codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1"},
	}
	for _, entry := range tests {
		if _, err := NewAgentBootstrapAllowlist([]AgentAdapterPermission{entry}); err == nil {
			t.Fatalf("malformed permission accepted: %#v", entry)
		}
	}
	if _, err := NewAgentBootstrapAllowlist([]AgentAdapterPermission{valid, valid}); err == nil {
		t.Fatal("duplicate permission accepted")
	}
}

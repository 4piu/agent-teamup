package httpapi

import (
	"context"
	"github.com/4piu/agent-teamup/internal/chat"
	"net/http"
	"strings"
	"testing"
)

const joinBody = `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"joiner","display_name":"Joiner","idempotency_key":"join-1"}`
const joinBootstrapBody = `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"joiner","display_name":"Joiner"}`

func TestAgentJoinIsEnrollmentOnly(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	if refused := fixture.request(http.MethodPost, "/v1/sessions/agent", joinBootstrapBody, "", nil); refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"not_enrolled"`) {
		t.Fatalf("unenrolled bootstrap status=%d body=%s", refused.Code, refused.Body.String())
	}
	assertAgentCount(t, fixture, 0)

	for i, wantReplay := range []bool{false, true} {
		join := fixture.request(http.MethodPost, "/v1/sessions/agent:join", joinBody, "", nil)
		body := join.Body.String()
		if join.Code != http.StatusOK || join.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(body, `"outcome":"enrolled"`) || strings.Contains(body, "session_handle") ||
			strings.Contains(body, "subject_value") || strings.Contains(body, `"replayed":true`) != wantReplay {
			t.Fatalf("join %d status=%d headers=%v body=%s", i, join.Code, join.Header(), body)
		}
	}
	assertAgentCount(t, fixture, 1)
	if attached := fixture.request(http.MethodPost, "/v1/sessions/agent", joinBootstrapBody, "", nil); attached.Code != http.StatusCreated {
		t.Fatalf("reattach after join status=%d body=%s", attached.Code, attached.Body.String())
	}
	conflict := strings.Replace(joinBody, `"Joiner"`, `"Other"`, 1)
	if response := fixture.request(http.MethodPost, "/v1/sessions/agent:join", conflict, "", nil); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "idempotency_conflict") {
		t.Fatalf("conflicting replay status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAgentJoinRejectsManagedOwnerUnknownFieldsAndQueries(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	managed := strings.Replace(joinBody, `"idempotency_key"`, `"managed_owner":{"binding_id":"b","acquisition_id":"a","revision":1},"idempotency_key"`, 1)
	for _, body := range []string{managed, strings.Replace(joinBody, `"join-1"`, `"bad key!"`, 1), `{}`} {
		if response := fixture.request(http.MethodPost, "/v1/sessions/agent:join", body, "", nil); response.Code != http.StatusBadRequest {
			t.Fatalf("invalid join status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if response := fixture.request(http.MethodPost, "/v1/sessions/agent:join?x=1", joinBody, "", nil); response.Code != http.StatusBadRequest {
		t.Fatalf("query join status=%d body=%s", response.Code, response.Body.String())
	}
	assertAgentCount(t, fixture, 0)
}

func TestAgentJoinPolicyDeniesBeforeAnyWrite(t *testing.T) {
	denied := newAPIFixture(t, nil)
	if response := denied.request(http.MethodPost, "/v1/sessions/agent:join", joinBody, "", nil); response.Code != http.StatusForbidden || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("default policy join status=%d body=%s", response.Code, response.Body.String())
	}
	assertAgentCount(t, denied, 0)
	refusing := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return chat.ErrForbidden }))
	if response := refusing.request(http.MethodPost, "/v1/sessions/agent:join", joinBody, "", nil); response.Code == http.StatusOK {
		t.Fatalf("refusing policy admitted join: %s", response.Body.String())
	}
	assertAgentCount(t, refusing, 0)
}

func assertAgentCount(t *testing.T, fixture *apiFixture, want int) {
	t.Helper()
	var count int
	if err := fixture.store.DB().QueryRow("SELECT count(*) FROM agent_members").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("agent members = %d, want %d", count, want)
	}
}

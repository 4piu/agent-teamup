package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestWorkerAttachUsesSubjectWithoutManagedAuthority(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(_ context.Context, _ AgentBootstrapRequest) error { return nil }))
	host, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	subject := "11111111-1111-4111-8111-111111111111"
	report := `{"adapter":"claude-stream-json","app_process":null,"background_tasks":0,"state":"starting","sub_state":null,"reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null,"rebind":{"command_id":"` + created.Command.CommandID + `","subject":{"namespace":"test-subject","value":"` + subject + `"}}}`
	if r := f.request(http.MethodPut, "/v1/hosts/self/workers/"+created.MemberID, report, host, nil); r.Code != 204 {
		t.Fatalf("rebind: %d %s", r.Code, r.Body)
	}
	body := `{"adapter_id":"claude-stream-json","adapter_version":"1","subject_namespace":"test-subject","subject_value":"` + subject + `","display_name":"Connector's name"}`
	for i := 0; i < 2; i++ {
		r := f.request(http.MethodPost, "/v1/sessions/agent", body, "", nil)
		if r.Code != 201 {
			t.Fatalf("attach %d: %d %s", i, r.Code, r.Body)
		}
		var result agentBootstrapResponse
		decodeResponse(t, r, &result)
		if result.Member.ID != created.MemberID || result.Member.ControlMode == nil || *result.Member.ControlMode != "managed" || result.Member.DisplayName != "HTTP worker" {
			t.Fatalf("attach changed member: %+v", result.Member)
		}
	}
	// No join or predecessor authority rows are needed to attach the admitted worker.
	for _, table := range []string{"agent_control_owners", "worker_bindings"} {
		var count int
		if err := f.store.DB().QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name=?", table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s count=%d error=%v", table, count, err)
		}
	}
	if r := f.request(http.MethodPost, "/v1/workers/"+created.MemberID+"/commands", `{"kind":"remove","args":{"conversation":"keep"},"idempotency_key":"remove-attach"}`, operator, nil); r.Code != 201 {
		t.Fatalf("remove: %d %s", r.Code, r.Body)
	}
	r := f.request(http.MethodPost, "/v1/sessions/agent", body, "", nil)
	if r.Code != 403 || !strings.Contains(r.Body.String(), `"code":"forbidden"`) || !strings.Contains(r.Body.String(), `"message":"This agent was removed from the room."`) {
		t.Fatalf("removed attach: %d %s", r.Code, r.Body)
	}
}

func TestWorkerAttachRefusesMissingOlderAndPredecessorAuthority(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(_ context.Context, _ AgentBootstrapRequest) error { return nil }))
	body := `{"adapter_id":"claude-stream-json","adapter_version":"1","subject_namespace":"test-subject","subject_value":"unknown-subject","display_name":"Unknown"}`
	r := f.request(http.MethodPost, "/v1/sessions/agent", body, "", nil)
	if r.Code != 409 || !strings.Contains(r.Body.String(), `"code":"not_enrolled"`) {
		t.Fatalf("unknown attach: %d %s", r.Code, r.Body)
	}
	r = f.rawRequest(http.MethodPost, "/v1/sessions/agent", body, "", nil)
	if r.Code != 409 || !strings.Contains(r.Body.String(), `"code":"teamup_updated"`) {
		t.Fatalf("old connector: %d %s", r.Code, r.Body)
	}
	for _, authority := range []string{`"managed_owner":null`, `"managed_owner":{"binding_id":"b","acquisition_id":"a","revision":1}`, `"launch_nonce":"secret"`} {
		r = f.request(http.MethodPost, "/v1/sessions/agent", strings.TrimSuffix(body, "}")+","+authority+"}", "", nil)
		if r.Code != 400 {
			t.Fatalf("obsolete authority %s: %d %s", authority, r.Code, r.Body)
		}
	}
}

package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestWorkerCallerPrecedesMalformedRequests(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	bootstrapOperator(t, f, true)
	joined := f.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"seam-worker","display_name":"Worker"}`)
	var agent struct {
		SessionHandle string `json:"session_handle"`
	}
	decodeResponse(t, joined, &agent)
	if joined.Code != 201 || agent.SessionHandle == "" {
		t.Fatalf("join: %d %s", joined.Code, joined.Body)
	}
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"POST", "/v1/workers?unexpected=1", 403},
		{"POST", "/v1/workers", 403},
		{"POST", "/v1/workers/invalid/commands", 403},
		{"GET", "/v1/workers/invalid/commands?unexpected=1", 403},
		{"GET", "/v1/workers/invalid/commands/invalid?unexpected=1", 403},
		{"GET", "/v1/workers/open-commands?unexpected=1", 200},
		{"GET", "/v1/workers/open-commands?limit=0", 200},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			r := f.request(tc.method, tc.path, `{`, agent.SessionHandle, nil)
			if r.Code != tc.status {
				t.Fatalf("got %d %s; want %d", r.Code, r.Body, tc.status)
			}
			if tc.status == 200 && strings.TrimSpace(r.Body.String()) != `{"items":[],"has_more":false}` {
				t.Fatalf("open set: %s", r.Body)
			}
		})
	}
}

func TestWorkerDismissalMissingUsesExactNotFound(t *testing.T) {
	f := newAPIFixture(t, nil)
	operator, human := bootstrapOperator(t, f, true)
	for _, id := range []string{human, "mem_00000000000000000000000000"} {
		r := f.request(http.MethodGet, "/v1/members/"+id+"/dismissal", "", operator, nil)
		if r.Code != 404 || strings.TrimSpace(r.Body.String()) != `{"error":{"code":"not_found","message":"No such worker."}}` {
			t.Errorf("%s: %d %s", id, r.Code, r.Body)
		}
	}
}

func TestWorkerReportSchemaRejectsStateSubStateCombinations(t *testing.T) {
	for _, tc := range []struct{ state, sub string }{{"running", "null"}, {"stopped", `"idle"`}, {"recovering", `"busy"`}} {
		request, _ := http.NewRequest(http.MethodPut, "/", strings.NewReader(`{"adapter":"claude-stream-json","app_process":null,"background_tasks":0,"state":"`+tc.state+`","sub_state":`+tc.sub+`,"reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null}`))
		request.Header.Set("Content-Type", "application/json")
		var body any
		if err := decodeWorkerBody(request, &body, "WorkerReport"); err == nil {
			t.Errorf("schema accepted %s/%s", tc.state, tc.sub)
		}
	}
}

func TestWorkerDismissalDoesNotPublishLegacyKind(t *testing.T) {
	f := newAPIFixture(t, nil)
	_, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	response := f.request(http.MethodPost, "/v1/members/"+created.MemberID+":dismiss", `{"expected_revision":1,"confirm":true,"options":{"delete_native_session":false},"idempotency_key":"seam-dismiss"}`, operator, nil)
	if response.Code != 200 {
		t.Fatalf("dismiss: %d %s", response.Code, response.Body)
	}
	if _, err := f.store.DB().Exec(`UPDATE member_dismissals SET kind='legacy',command_id=NULL,actor_scope=NULL,delete_native_session=NULL,epoch_before=NULL,epoch_after=NULL WHERE member_id=?`, created.MemberID); err != nil {
		t.Fatal(err)
	}
	response = f.request(http.MethodGet, "/v1/members/"+created.MemberID+"/dismissal", "", operator, nil)
	if response.Code != 500 || strings.Contains(response.Body.String(), `"kind":"legacy"`) {
		t.Fatalf("unsupported row: %d %s", response.Code, response.Body)
	}
}

func TestWorkerReportSchemaAcceptsValidStateSubStateCombinations(t *testing.T) {
	for _, tc := range []struct{ state, sub string }{{"running", `"idle"`}, {"running", `"busy"`}, {"starting", "null"}, {"recovering", "null"}, {"stopped", "null"}, {"needs_you", "null"}} {
		request, _ := http.NewRequest(http.MethodPut, "/", strings.NewReader(`{"adapter":"claude-stream-json","app_process":null,"background_tasks":0,"state":"`+tc.state+`","sub_state":`+tc.sub+`,"reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null}`))
		request.Header.Set("Content-Type", "application/json")
		var body any
		if err := decodeWorkerBody(request, &body, "WorkerReport"); err != nil {
			t.Errorf("schema refused %s/%s: %v", tc.state, tc.sub, err)
		}
	}
}

package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// U-7: the activity update is a live projection, never a durable report.
func TestWorkerviewActivityHTTP(t *testing.T) {
	f := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	report := `{"adapter":"claude-stream-json","state":"running","sub_state":"busy","reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"recovering_since":null}`
	if res := f.request(http.MethodPut, "/v1/hosts/self/workers/"+created.MemberID, report, host, nil); res.Code != 204 {
		t.Fatalf("report: %d %s", res.Code, res.Body)
	}
	var before int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM durable_events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	path := "/v1/hosts/self/workers/" + created.MemberID + "/activity"
	if res := f.request(http.MethodPut, path, `{"text":"Running go test ./..."}`, host, nil); res.Code != 204 {
		t.Fatalf("activity: %d %s", res.Code, res.Body)
	}
	res := f.request(http.MethodGet, "/v1/members/"+created.MemberID, "", operator, nil)
	if !strings.Contains(res.Body.String(), `"activity":{"text":"Running go test ./...","since":`) {
		t.Fatalf("projection: %s", res.Body)
	}
	var after int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM durable_events`).Scan(&after); err != nil || after != before {
		t.Fatalf("activity changed durable events %d -> %d (%v)", before, after, err)
	}
	for _, body := range []string{`{}`, `{"text":""}`, `{"text":1}`, `{"text":"ok","extra":true}`} {
		if res := f.request(http.MethodPut, path, body, host, nil); res.Code != 400 {
			t.Fatalf("invalid %s: %d %s", body, res.Code, res.Body)
		}
	}
	if res := f.request(http.MethodPut, path, `{"text":null}`, host, nil); res.Code != 204 {
		t.Fatalf("clear: %d %s", res.Code, res.Body)
	}
}

// U-8: access denial precedes member and cursor validation.
func TestWorkerviewConversationHTTPRefusals(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, f, true)
	agent, _ := bootstrapTestAgent(t, f, "workerview-agent")
	path := "/v1/workers/mem_00000000000000000000000000/conversation?before=a&after=b"
	res := f.request(http.MethodGet, path, "", agent, nil)
	if res.Code != 403 || !strings.Contains(res.Body.String(), "Only the room operator can read a worker's conversation.") {
		t.Fatalf("agent: %d %s", res.Code, res.Body)
	}
	res = f.request(http.MethodGet, path, "", operator, nil)
	if res.Code != 404 || !strings.Contains(res.Body.String(), "No such worker.") {
		t.Fatalf("missing: %d %s", res.Code, res.Body)
	}
}

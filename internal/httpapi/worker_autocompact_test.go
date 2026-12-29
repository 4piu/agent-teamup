package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestHTTPWorkerAutocompactRoundTripAndCommandShape(t *testing.T) {
	f := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	for _, value := range []string{`"auto"`, `150000`, `null`} {
		body := `{"adapter":"claude-stream-json","app_process":null,"background_tasks":0,"state":"running","sub_state":"idle","reason":null,"model":null,"effort":null,"context":null,"autocompact":` + value + `,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null}`
		r := f.request(http.MethodPut, "/v1/hosts/self/workers/"+created.MemberID, body, host, nil)
		if r.Code != 204 {
			t.Fatalf("report: %d %s", r.Code, r.Body)
		}
		r = f.request(http.MethodGet, "/v1/members/"+created.MemberID, "", operator, nil)
		var member struct {
			Worker map[string]json.RawMessage `json:"worker"`
		}
		decodeResponse(t, r, &member)
		if r.Code != 200 || string(member.Worker["autocompact"]) != value {
			t.Fatalf("projection: %d %s", r.Code, r.Body)
		}
	}
	r := f.request(http.MethodPost, "/v1/workers/"+created.MemberID+"/commands", `{"kind":"change_autocompact","args":{"autocompact":200000},"idempotency_key":"set-limit"}`, operator, nil)
	if r.Code != 201 || !strings.Contains(r.Body.String(), `"kind":"change_autocompact"`) {
		t.Fatalf("command: %d %s", r.Code, r.Body)
	}
	r = f.request(http.MethodGet, "/v1/workers/"+created.MemberID+"/commands?limit=1", "", operator, nil)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"kind":"change_autocompact"`) {
		t.Fatalf("history: %d %s", r.Code, r.Body)
	}
	r = f.request(http.MethodGet, "/v1/hosts/self/commands?state=pending", "", host, nil)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"autocompact":200000`) {
		t.Fatalf("relay: %d %s", r.Code, r.Body)
	}
	for _, value := range []string{`null`, `0`, `"wrong"`} {
		r = f.request(http.MethodPost, "/v1/workers/"+created.MemberID+"/commands", `{"kind":"change_autocompact","args":{"autocompact":`+value+`},"idempotency_key":"invalid-limit"}`, operator, nil)
		if r.Code != 400 {
			t.Fatalf("accepted %s: %d %s", value, r.Code, r.Body)
		}
	}
}

package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestHTTPWorkerContextLatestReport(t *testing.T) {
	f := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	for _, expected := range []string{
		`{"used_tokens":80000,"window_tokens":200000}`,
		`{"used_tokens":12000,"window_tokens":null}`,
		`null`,
	} {
		body := fmt.Sprintf(`{"adapter":"claude-stream-json","app_process":null,"background_tasks":0,"state":"running","sub_state":"idle","reason":null,"model":null,"effort":null,"context":%s,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null}`, expected)
		response := f.request(http.MethodPut, "/v1/hosts/self/workers/"+created.MemberID, body, host, nil)
		if response.Code != http.StatusNoContent {
			t.Fatalf("report = %d %s", response.Code, response.Body)
		}
		response = f.request(http.MethodGet, "/v1/members/"+created.MemberID, "", operator, nil)
		var member struct {
			Worker map[string]json.RawMessage `json:"worker"`
		}
		decodeResponse(t, response, &member)
		if response.Code != http.StatusOK || string(member.Worker["context"]) != expected {
			t.Errorf("member.context = %d %s; want %s", response.Code, response.Body, expected)
		}
	}
}

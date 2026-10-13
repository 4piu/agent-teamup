package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestHumanStatusRouteAuthorityAndShape(t *testing.T) {
	f := newMailboxAPIFixture(t)
	put := func(handle, body string) (int, string) {
		r := f.api.request(http.MethodPut, "/v1/session/human-status", body, handle, nil)
		return r.Code, r.Body.String()
	}
	if code, body := put(f.operator, `{"state":"busy","automatic":false}`); code != http.StatusOK || body != `{"human_status":{"state":"busy","automatic":false,"updated_at":`+body[len(`{"human_status":{"state":"busy","automatic":false,"updated_at":`):] {
		t.Fatalf("set busy = %d %s", code, body)
	}
	if code, body := put(f.operator, `{"state":"away","automatic":true}`); code != http.StatusOK || !strings.Contains(body, `"state":"busy"`) {
		t.Fatalf("automatic away over busy = %d %s", code, body)
	}
	for name, tc := range map[string]struct {
		handle, body string
		code         int
	}{
		"automatic busy": {f.operator, `{"state":"busy","automatic":true}`, http.StatusBadRequest},
		"unknown state":  {f.operator, `{"state":"lunch","automatic":false}`, http.StatusBadRequest},
		"missing field":  {f.operator, `{"state":"busy"}`, http.StatusBadRequest},
		"agent session":  {f.agentHandle, `{"state":"busy","automatic":false}`, http.StatusForbidden},
	} {
		if code, body := put(tc.handle, tc.body); code != tc.code {
			t.Fatalf("%s = %d %s", name, code, body)
		}
	}
	unattached, _ := bootstrapOperator(t, f.api, false)
	if code, body := put(unattached, `{"state":"away","automatic":false}`); code != http.StatusForbidden {
		t.Fatalf("unattached operator = %d %s", code, body)
	}
	member := f.api.request(http.MethodGet, "/v1/members/"+f.humanID, "", f.agentHandle, nil)
	assertContractSchema(t, "/components/schemas/Member", member.Body.Bytes())
	agent := f.api.request(http.MethodGet, "/v1/members/"+f.agentMember, "", f.agentHandle, nil)
	if !strings.Contains(agent.Body.String(), `"human_status":null`) {
		t.Fatalf("agent member = %s", agent.Body.String())
	}
}

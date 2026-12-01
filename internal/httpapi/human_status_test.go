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
	if code, body := put(f.operator, `{"state":"away","automatic":true,"idle_minutes":10}`); code != http.StatusOK || !strings.Contains(body, `"state":"busy"`) {
		t.Fatalf("automatic away over busy = %d %s", code, body)
	}
	if code, body := put(f.operator, `{"state":"away","automatic":false}`); code != http.StatusOK {
		t.Fatalf("manual away = %d %s", code, body)
	}
	if code, body := put(f.operator, `{"state":"away","automatic":true,"idle_minutes":10}`); code != http.StatusOK ||
		!strings.Contains(body, `"state":"away","automatic":false`) {
		t.Fatalf("automatic away over manual away = %d %s", code, body)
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

func TestHumanActivityAndAutomaticAway(t *testing.T) {
	f := newMailboxAPIFixture(t)
	report := func(handle string) (int, string) {
		response := f.api.request(http.MethodPost, "/v1/session/human-activity", "", handle, nil)
		return response.Code, response.Body.String()
	}
	unattached, _ := bootstrapOperator(t, f.api, false)
	for _, handle := range []string{f.agentHandle, unattached} {
		if code, body := report(handle); code != http.StatusForbidden {
			t.Errorf("activity without an attached human operator = %d %s", code, body)
		}
	}
	if code, body := report(f.operator); code != http.StatusNoContent || body != "" {
		t.Errorf("activity = %d %s", code, body)
	}
	otherDevice, _ := bootstrapOperator(t, f.api, true)
	for _, value := range []string{"10", "10.0", "1e1"} {
		t.Run(value, func(t *testing.T) {
			response := f.api.request(http.MethodPut, "/v1/session/human-status", `{"state":"away","automatic":true,"idle_minutes":`+value+`}`, otherDevice, nil)
			if response.Code != http.StatusConflict {
				t.Fatalf("automatic away = %d %s", response.Code, response.Body)
			}
			assertContractSchema(t, "/paths/~1v1~1session~1human-status/put/responses/409/content/application~1json/schema", response.Body.Bytes())
			var refusal struct {
				Error        string `json:"error"`
				RetryAfterMS int64  `json:"retry_after_ms"`
			}
			decodeResponse(t, response, &refusal)
			if refusal.Error != "active_elsewhere" || refusal.RetryAfterMS <= 0 || refusal.RetryAfterMS > 600000 {
				t.Fatalf("automatic away refusal = %+v", refusal)
			}
		})
	}
}

func TestHumanStatusIdleMinutesFieldRules(t *testing.T) {
	f := newMailboxAPIFixture(t)
	const invalidIdleMinutes = "idle_minutes must be one of 5, 10, 15, 30, or 60"
	for _, tc := range []struct{ body, message string }{
		{`{"state":"away","automatic":true}`, "idle_minutes is required for an automatic away"},
		{`{"state":"away","automatic":false,"idle_minutes":10}`, "idle_minutes is only for an automatic away"},
		{`{"state":"available","automatic":true,"idle_minutes":10}`, "idle_minutes is only for an automatic away"},
		{`{"state":"busy","automatic":false,"idle_minutes":null}`, "idle_minutes is only for an automatic away"},
		{`{"state":"away","automatic":true,"idle_minutes":10.000000000000000001}`, invalidIdleMinutes},
		{`{"state":"away","automatic":true,"idle_minutes":6}`, invalidIdleMinutes},
		{`{"state":"away","automatic":true,"idle_minutes":null}`, invalidIdleMinutes},
		{`{"state":"away","automatic":true,"idle_minutes":"10"}`, invalidIdleMinutes},
	} {
		response := f.api.request(http.MethodPut, "/v1/session/human-status", tc.body, f.operator, nil)
		var failure struct {
			Error struct{ Code, Message string }
		}
		decodeResponse(t, response, &failure)
		if response.Code != http.StatusBadRequest || failure.Error.Code != "invalid_request" ||
			failure.Error.Message != tc.message {
			t.Errorf("%s = %d %s, want invalid_request %q", tc.body, response.Code, response.Body, tc.message)
		}
	}
}

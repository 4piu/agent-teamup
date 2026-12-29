package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestLimitedWorkerReportWireAdmission(t *testing.T) {
	f := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	const base = `{"adapter":"claude-stream-json","app_process":null,"background_tasks":0,"state":"limited","sub_state":null,"reason":"Claude Code reached its usage limit.","model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":"2026-11-06T01:00:00Z","reason_detail":null,"recovering_since":null}`
	window := map[string]any{"bucket_id": "claude", "bucket_label": nil, "slot": "five_hour", "kind": "five_hour", "window_minutes": 300, "used_percent": 6, "resets_at": "2026-11-06T01:00:00Z", "observed_at": "2026-11-05T23:00:00Z", "source": "claude.stream", "historical": false}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		status int
	}{
		{"limited empty", func(m map[string]any) {}, 204},
		{"limited window", func(m map[string]any) { m["limits"] = []any{window} }, 204},
		{"missing deadline", func(m map[string]any) { delete(m, "resumes_at") }, 400},
		{"bad deadline", func(m map[string]any) { m["resumes_at"] = "tomorrow" }, 400},
		{"substate", func(m map[string]any) { m["sub_state"] = "idle" }, 400},
		{"deadline in stopped", func(m map[string]any) { m["state"] = "stopped" }, 400},
		{"old quota", func(m map[string]any) { m["quota"] = []any{} }, 400},
		{"too many windows", func(m map[string]any) {
			m["limits"] = []any{window, window, window, window, window, window, window, window, window}
		}, 400},
		{"null windows", func(m map[string]any) { m["limits"] = nil }, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(base), &m); err != nil {
				t.Fatal(err)
			}
			tc.change(m)
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			response := f.request(http.MethodPut, "/v1/hosts/self/workers/"+created.MemberID, string(raw), host, nil)
			if response.Code != tc.status {
				t.Fatalf("%d want %d: %s", response.Code, tc.status, response.Body)
			}
		})
	}
	response := f.request(http.MethodGet, "/v1/members/"+created.MemberID, "", operator, nil)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"state":"limited"`) || !strings.Contains(response.Body.String(), `"used_percent":6`) {
		t.Fatal(response.Code, response.Body)
	}
	cleared := strings.Replace(base, `"resumes_at":"2026-11-06T01:00:00Z"`, `"resumes_at":null`, 1)
	response = f.request(http.MethodPut, "/v1/hosts/self/workers/"+created.MemberID, cleared, host, nil)
	if response.Code != http.StatusNoContent {
		t.Fatal(response.Code, response.Body)
	}
	response = f.request(http.MethodGet, "/v1/members/"+created.MemberID, "", operator, nil)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":"limited"`) ||
		!strings.Contains(response.Body.String(), `"resumes_at":null`) {
		t.Fatal(response.Code, response.Body)
	}
}

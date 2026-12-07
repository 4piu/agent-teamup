//go:build linux

package conformance

import (
	"bufio"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLimitResumeInterface(t *testing.T) {
	harness := newConformanceHarness(t)
	project := harness.project(t, "limit-resume")
	harness.run(t, project, "start")
	api := harness.api(t, project)
	operator := api.operator()
	bootstrap := func(subject string) (string, string) {
		t.Helper()
		code, attached := api.joinAndBootstrap(map[string]any{
			"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
			"subject_value": subject, "display_name": subject,
		})
		if code != http.StatusCreated {
			t.Fatalf("bootstrap %s: %d %#v", subject, code, attached)
		}
		return attached["session_handle"].(string), attached["member"].(map[string]any)["id"].(string)
	}
	agent, memberID := bootstrap("held")
	path := "/v1/members/" + memberID + "/limit-retry"
	code, snapshot := api.request(http.MethodGet, "/v1/snapshot", nil, agent)
	if code != http.StatusOK {
		t.Fatalf("snapshot: %d %#v", code, snapshot)
	}
	values := snapshot["settings"].(map[string]any)["values"].(map[string]any)
	if values["limit_resume"] != "always" || values["limit_retry_interval_ms"] != json.Number("1800000") {
		t.Fatalf("limit policy defaults: %#v", values)
	}
	checkRetry := func(path, handle string, want int, errorCode string) {
		t.Helper()
		code, result := api.request(http.MethodPost, path, nil, handle)
		if code != want {
			t.Fatalf("retry: %d %#v, want %d", code, result, want)
		}
		if errorCode != "" {
			if value, ok := result["error"].(map[string]any); !ok || value["code"] != errorCode {
				t.Fatalf("retry error: %#v, want %s", result, errorCode)
			}
		} else if len(result) != 0 {
			t.Fatalf("accepted retry has a body: %#v", result)
		}
	}
	checkRetry(path, operator, http.StatusConflict, "not_held")
	checkRetry("/v1/members/mem_00000000000000000000000000/limit-retry", operator, http.StatusNotFound, "not_found")
	checkRetry(path, agent, http.StatusForbidden, "forbidden")

	now := time.Now().UTC()
	hold := map[string]any{"since": now.Format(time.RFC3339Nano), "resets_at": nil, "retry_at": now.Add(30 * time.Minute).Format(time.RFC3339Nano)}
	status := map[string]any{
		"status": "unavailable", "reason": map[string]any{"code": "usage_limited", "summary": "Claude Code reached its usage limit."},
		"observed_at": hold["since"], "limit_hold": hold,
		"native_support": map[string]bool{"start": true, "queue": true, "steer": false, "interrupt": false},
	}
	code, publication := api.request(http.MethodPut, "/v1/session/agent-status", status, agent)
	if code != http.StatusOK || !reflect.DeepEqual(publication["limit_hold"], hold) {
		t.Fatalf("publication: %d %#v", code, publication)
	}
	code, member := api.request(http.MethodGet, "/v1/members/"+memberID, nil, operator)
	if activity, ok := member["activity"].(map[string]any); code != http.StatusOK || !ok || !reflect.DeepEqual(activity["limit_hold"], hold) {
		t.Fatalf("member projection: %d %#v", code, member)
	}

	client := *api.client
	client.Timeout = 5 * time.Second
	openStream := func(handle string) *bufio.Reader {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://teamup.local/v1/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Accept", "text/event-stream")
		request.Header.Set("Authorization", "TeamupSession "+handle)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { response.Body.Close() })
		if response.StatusCode != http.StatusOK {
			t.Fatalf("stream: %d", response.StatusCode)
		}
		reader := bufio.NewReader(response.Body)
		if first := readServiceSSEEvent(t, reader); !strings.Contains(first, "event: live.snapshot\n") {
			t.Fatalf("first event: %q", first)
		}
		return reader
	}
	targetStream, operatorStream := openStream(agent), openStream(operator)
	checkRetry(path, operator, http.StatusAccepted, "")
	// A fresh status publication gives both streams a marker after the retry.
	status["status"], status["reason"], status["limit_hold"] = "idle", nil, nil
	status["observed_at"] = now.Add(time.Nanosecond).Format(time.RFC3339Nano)
	code, publication = api.request(http.MethodPut, "/v1/session/agent-status", status, agent)
	if value, present := publication["limit_hold"]; code != http.StatusOK || !present || value != nil {
		t.Fatalf("cleared publication: %d %#v", code, publication)
	}
	for _, stream := range []struct {
		reader *bufio.Reader
		target bool
	}{{targetStream, true}, {operatorStream, false}} {
		retries := 0
		for i := 0; i < 20; i++ {
			frame := readServiceSSEEvent(t, stream.reader)
			if strings.Contains(frame, "event: member.limit_retry\n") {
				retries++
				want := "event: member.limit_retry\ndata: {\"type\":\"member.limit_retry\",\"member_id\":\"" + memberID + "\"}\n\n"
				if frame != want {
					t.Fatalf("retry frame: %q", frame)
				}
			}
			if strings.Contains(frame, "event: live.member\n") && strings.Contains(frame, "\"limit_hold\":null") {
				break
			}
		}
		if stream.target && retries != 1 || !stream.target && retries != 0 {
			t.Fatalf("retry frames=%d for target=%v", retries, stream.target)
		}
	}
	checkRetry(path, operator, http.StatusConflict, "not_held")
}

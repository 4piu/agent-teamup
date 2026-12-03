package codex

import (
	"fmt"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestCodexLimitEvidenceFromRollout(t *testing.T) {
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var got []localroom.LimitObservation
	observer := &rolloutObserver{publishLimit: func(o localroom.LimitObservation) { got = append(got, o) }}
	turn := func(timestamp time.Time, kind, detail string) {
		t.Helper()
		line := []byte(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":%q,"turn_id":"root"%s}}`, timestamp.Format(time.RFC3339Nano), kind, detail))
		record, err := parseRolloutLifecycle(line)
		if err != nil || record == nil {
			t.Fatalf("invalid fixture: %s: %v", line, err)
		}
		observer.observeLimitTurn(record)
	}
	window := func(timestamp time.Time, percent int) {
		t.Helper()
		line := []byte(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":%d,"window_minutes":300,"resets_at":%d},"secondary":{"used_percent":100,"window_minutes":10080,"resets_at":%d}}}}`, timestamp.Format(time.RFC3339Nano), percent, at.Add(time.Hour).Unix(), at.Add(2*time.Hour).Unix()))
		patch, err := parseRolloutRuntime(line)
		if err != nil {
			t.Fatal(err)
		}
		observer.observeLimitWindows(patch.Limits)
	}
	window(at.Add(-time.Second), 100)
	turn(at, "task_complete", "")
	turn(at, "task_complete", `,"error":{"codex_error_info":"server_overloaded","message":"usage_limit_exceeded"}`)
	if len(got) != 1 || !got[0].Succeeded {
		t.Fatalf("non-limit signals: %+v", got)
	}
	turn(at, "task_complete", `,"error":{"codex_error_info":"usage_limit_exceeded"}`)
	window(at.Add(-time.Second), 100)
	window(at.Add(time.Second), 100)
	if len(got) != 3 || got[1].Source != "codex" || got[1].ResetsAt != nil || !got[2].ResetOnly || got[2].ResetsAt == nil || !got[2].ResetsAt.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("limit observations: %+v", got)
	}
}

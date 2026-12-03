package claude

import (
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestClaudeStopFailureLimitEvidence(t *testing.T) {
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	early, latest, partial := at.Add(time.Hour), at.Add(2*time.Hour), at.Add(3*time.Hour)
	windows := []connectorchat.RuntimeLimitWindow{{UsedPercent: 100, ResetsAt: &early}, {UsedPercent: 100, ResetsAt: &latest}, {UsedPercent: 99, ResetsAt: &partial}}
	obs := claudeLimitObservation("root", "stop_failure", "rate_limit", false, at, windows)
	if obs.Source != "claude" || obs.ResetsAt == nil || !obs.ResetsAt.Equal(latest) {
		t.Fatalf("StopFailure did not report latest exhausted reset: %+v", obs)
	}
	for _, tc := range []struct{ event, failure string }{{"stop", ""}, {"stop_failure", "overloaded"}, {"user_prompt_submit", ""}} {
		obs := claudeLimitObservation("root", tc.event, tc.failure, false, at, windows)
		if obs.Source != "" || obs.ResetsAt != nil || obs.Succeeded != (tc.event == "stop") {
			t.Fatalf("%+v unexpectedly classified as limit: %+v", tc, obs)
		}
	}
}

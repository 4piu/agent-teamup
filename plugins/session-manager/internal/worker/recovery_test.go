package worker

import (
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

// H11 / R-25: the retry policy is unbounded in attempts, bounded in delay.
func TestRecoveryBackoffNeverGivesUp(t *testing.T) {
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second}
	var delay time.Duration
	for attempt := range 1000 {
		delay = nextRecoveryDelay(delay)
		expected := 30 * time.Second
		if attempt < len(want) {
			expected = want[attempt]
		}
		if delay != expected {
			t.Fatalf("attempt %d delay=%s want %s", attempt+1, delay, expected)
		}
	}
	if got := nextRecoveryDelay(0); got != time.Second {
		t.Fatalf("new recovery cycle did not reset: %s", got)
	}
}

// H11 / R-25: fake time crosses the strict boundary; every check uses the
// current setting, rather than a threshold captured when recovery started.
func TestRecoveryWarningBoundaryAndLiveSetting(t *testing.T) {
	since := time.Unix(1000, 0)
	now := since
	doc := config.Document{}
	check := func(state string, want string) {
		t.Helper()
		threshold, err := doc.RecoveryWarning()
		if err != nil {
			t.Fatal(err)
		}
		if got := recoveryWarning(state, "Claude Code", since, now, threshold); got != want {
			t.Fatalf("state=%s elapsed=%s threshold=%s: warning=%q want %q", state, now.Sub(since), threshold, got, want)
		}
	}
	check("recovering", "")
	now = since.Add(time.Minute)
	check("recovering", "")
	now = now.Add(time.Microsecond)
	warning := "Can't reach Claude Code. Still trying."
	check("recovering", warning)
	longer := 120000
	doc.RecoveryWarningMs = &longer
	check("recovering", "")
	shorter := 5000
	doc.RecoveryWarningMs = &shorter
	check("recovering", warning)
	for _, state := range []string{"starting", "running", "stopped", "needs_you", "removed"} {
		check(state, "")
	}
	// A new recovery has no warning retained from the previous cycle.
	since = now
	check("recovering", "")
}

// H10 / R-23: human-action text is available only for classified reasons.
// This does not grant Claude new quota/setup classification evidence.
func TestNeedsYouText(t *testing.T) {
	for _, row := range []struct {
		class failureClass
		want  string
	}{
		{conversationUnavailable, "The conversation can't be opened. Clear it to start a new one, or remove the worker."},
		{authRequired, "Sign in to Claude Code on this machine, then press Start."},
		{quotaExhausted, "Claude Code quota is used up. Start again after it resets."},
		{setupRequired, "Claude Code needs setup on this machine: missing executable. Then press Start."},
	} {
		got, err := needsYouText(row.class, "Claude Code", "missing executable")
		if err != nil || got != row.want {
			t.Fatalf("%s: text=%q error=%v; want %q", row.class, got, err, row.want)
		}
	}
	for _, class := range []failureClass{recoverable, "unknown", ""} {
		if got, err := needsYouText(class, "Claude Code", ""); err == nil || got != "" {
			t.Fatalf("unclassified failure %q produced human-action text %q, error=%v", class, got, err)
		}
	}
}

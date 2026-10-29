package worker

import (
	"testing"
	"time"
)

func TestJoinRequiresCurrentLaunchAndRoomJoin(t *testing.T) {
	for _, row := range []struct {
		expected, presented string
		joined, want        bool
	}{
		{"current", "current", true, true},
		{"current", "current", false, false},
		{"current", "old", true, false},
		{"current", "", true, false},
		{"", "", true, false},
	} {
		if got := joinedCurrentLaunch(row.expected, row.presented, row.joined); got != row.want {
			t.Fatalf("%+v: joined=%v", row, got)
		}
	}
}

// The actor snapshots the live setting for this start; a reload affects the
// next start rather than moving an already scheduled deadline.
func TestJoinDeadlineAndExactFailureText(t *testing.T) {
	start := time.Unix(1000, 0)
	deadline := start.Add(120 * time.Second)
	if joinExpired(deadline.Add(-time.Nanosecond), deadline) {
		t.Fatal("expired before deadline")
	}
	if !joinExpired(deadline, deadline) || !joinExpired(deadline.Add(time.Second), deadline) {
		t.Fatal("did not expire at deadline")
	}
	for _, row := range []struct {
		timeout time.Duration
		text    string
	}{
		{120 * time.Second, "The app started but didn't connect to the room within 120 s."},
		{10001 * time.Millisecond, "The app started but didn't connect to the room within 10.001 s."},
	} {
		if got := joinFailureText(row.timeout); got != row.text {
			t.Fatalf("text=%q want %q", got, row.text)
		}
	}
	if appStartTimeout != 15*time.Second {
		t.Fatalf("start bound=%s", appStartTimeout)
	}
}

// system/host.md §§2–3: timeout and exit-before-join share this decision.
func TestJoinFailureByOperationAndCommit(t *testing.T) {
	for _, row := range []struct {
		kind          string
		committed     bool
		undo, recover bool
		outcome       string
	}{
		{"create", false, true, false, "failed"},
		{"add_existing", false, true, false, "failed"},
		{"clear", false, true, false, "failed"},
		{"clear", true, false, true, "done"},
		{"start", true, false, true, "done"},
		{"recovery", false, false, true, ""},
	} {
		action, err := failedJoin(row.kind, row.committed)
		if err != nil || action.undo != row.undo || action.recover != row.recover || action.outcome != row.outcome {
			t.Fatalf("%+v: action=%+v error=%v", row, action, err)
		}
	}
	for _, row := range []struct {
		kind      string
		committed bool
	}{
		{"create", true}, {"add_existing", true}, {"stop", true}, {"unknown", false},
	} {
		if _, err := failedJoin(row.kind, row.committed); err == nil {
			t.Fatalf("invalid join context accepted: %+v", row)
		}
	}
}

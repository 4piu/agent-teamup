package codex

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type rolloutFixture struct {
	t        *testing.T
	path     string
	observer *rolloutObserver
	now      time.Time
	ordinal  int
}

func newRolloutFixture(t *testing.T) *rolloutFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rollout-2026-10-05T00-00-00-thread.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	observer := &rolloutObserver{locate: func() (string, error) { return path, nil }}
	observer.reset()
	return &rolloutFixture{t: t, path: path, observer: observer, now: time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)}
}

func (fixture *rolloutFixture) append(text string) {
	fixture.t.Helper()
	file, err := os.OpenFile(fixture.path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		fixture.t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(text); err != nil {
		fixture.t.Fatal(err)
	}
}

// record writes one real-shaped lifecycle line (key names from local
// rollouts) and returns its timestamp.
func (fixture *rolloutFixture) record(kind, turn, extra string) time.Time {
	fixture.ordinal++
	at := fixture.now.Add(time.Duration(fixture.ordinal) * time.Millisecond)
	fixture.append(fmt.Sprintf(`{"timestamp":%q,"ordinal":%d,"type":"event_msg","payload":{"type":%q,"turn_id":%q%s}}`+"\n",
		at.Format(time.RFC3339Nano), fixture.ordinal, kind, turn, extra))
	return at
}

func (fixture *rolloutFixture) poll() nativeActivity {
	fixture.now = fixture.now.Add(rolloutPollInterval)
	activity, _ := fixture.observer.poll(fixture.now)
	return activity
}

func expectActivity(t *testing.T, activity nativeActivity, status string, at *time.Time) {
	t.Helper()
	if activity.Status != status {
		t.Fatalf("status = %q (reason %+v), want %q", activity.Status, activity.Reason, status)
	}
	if at != nil && (activity.ObservedAt == nil || !activity.ObservedAt.Equal(*at)) {
		t.Fatalf("observed_at = %v, want %v", activity.ObservedAt, *at)
	}
}

func TestRolloutStartupNeedsValidatedTerminalEvidence(t *testing.T) {
	empty := newRolloutFixture(t)
	expectActivity(t, empty.poll(), "unknown", nil)

	closed := newRolloutFixture(t)
	closed.record("task_started", "turn-1", "")
	ended := closed.record("task_complete", "turn-1", `,"last_agent_message":"done"`)
	expectActivity(t, closed.poll(), "idle", &ended)

	// A turn left open in history may be live or abandoned by a crash: unknown
	// until a record read live settles it.
	open := newRolloutFixture(t)
	open.record("task_started", "turn-1", "")
	expectActivity(t, open.poll(), "unknown", nil)
	settled := open.record("task_complete", "turn-1", "")
	expectActivity(t, open.poll(), "idle", &settled)
}

func TestRolloutLiveTurnLifecycle(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "turn-0", "")
	fixture.record("task_complete", "turn-0", "")
	expectActivity(t, fixture.poll(), "idle", nil)

	started := fixture.record("task_started", "turn-1", "")
	expectActivity(t, fixture.poll(), "busy", &started)
	aborted := fixture.record("turn_aborted", "turn-1", `,"reason":"interrupted"`)
	expectActivity(t, fixture.poll(), "idle", &aborted)

	// A queued successor starts its own turn.
	fixture.record("task_started", "turn-2", "")
	expectActivity(t, fixture.poll(), "busy", nil)
	failed := fixture.record("task_complete", "turn-2", `,"error":{"message":"model unavailable"}`)
	activity := fixture.poll()
	expectActivity(t, activity, "unknown", &failed)
	if activity.Reason == nil || activity.Reason.Code != "unknown_failure" {
		t.Fatalf("failed turn reason = %+v", activity.Reason)
	}
}

func TestRolloutNestedTurnKeepsRootBusy(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "turn-0", "")
	fixture.record("task_complete", "turn-0", "")
	fixture.poll()
	fixture.record("task_started", "root", "")
	fixture.record("task_started", "child", `,"root_turn_id":"root"`)
	fixture.record("task_complete", "child", "")
	expectActivity(t, fixture.poll(), "busy", nil)
	fixture.record("task_complete", "root", "")
	expectActivity(t, fixture.poll(), "idle", nil)
}

func TestRolloutIgnoresUnrelatedOutputAndUnknownTerminals(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "turn-0", "")
	fixture.record("task_complete", "turn-0", "")
	expectActivity(t, fixture.poll(), "idle", nil)
	// Content that merely mentions lifecycle names, and a terminal for a turn
	// never seen starting, must not revive or change work state.
	fixture.append(`{"timestamp":"2026-10-05T00:00:01Z","type":"response_item","payload":{"type":"message","text":"\"task_started\" \"event_msg\""}}` + "\n")
	fixture.record("task_complete", "old-turn", "")
	expectActivity(t, fixture.poll(), "idle", nil)
}

func TestRolloutPartialTrailingLineWaitsForNewline(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "turn-0", "")
	fixture.record("task_complete", "turn-0", "")
	fixture.poll()
	line := `{"timestamp":"2026-10-05T00:00:02Z","ordinal":9,"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}`
	fixture.append(line[:40])
	expectActivity(t, fixture.poll(), "idle", nil)
	fixture.append(line[40:] + "\n")
	expectActivity(t, fixture.poll(), "busy", nil)
}

func TestRolloutLostLifecycleEvidenceFailsClosed(t *testing.T) {
	for name, line := range map[string]string{
		"oversized terminal": `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1","last_agent_message":"` + strings.Repeat("x", rolloutMaxLineBytes) + `"}}`,
		"malformed terminal": `{"type":"event_msg","payload":{"type":"task_complete","turn_id":`,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newRolloutFixture(t)
			fixture.record("task_started", "turn-0", "")
			fixture.record("task_complete", "turn-0", "")
			fixture.poll()
			fixture.record("task_started", "turn-1", "")
			expectActivity(t, fixture.poll(), "busy", nil)
			fixture.append(line + "\n")
			expectActivity(t, fixture.poll(), "unknown", nil)
			// Confidence returns only after a root turn is seen start to end.
			fixture.record("task_started", "turn-2", "")
			expectActivity(t, fixture.poll(), "busy", nil)
			fixture.record("task_complete", "turn-2", "")
			expectActivity(t, fixture.poll(), "idle", nil)
		})
	}
}

func TestRolloutOversizedNonLifecycleLineIsDiscardedWithoutBuffering(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "turn-0", "")
	fixture.record("task_complete", "turn-0", "")
	fixture.poll()
	fixture.append(`{"type":"response_item","payload":{"text":"` + strings.Repeat("y", 3*rolloutMaxLineBytes) + `"}}` + "\n")
	expectActivity(t, fixture.poll(), "idle", nil)
	if len(fixture.observer.partial) != 0 {
		t.Fatalf("discarded line was buffered: %d bytes", len(fixture.observer.partial))
	}
}

func TestRolloutStartupReadsOnlyBoundedTail(t *testing.T) {
	fixture := newRolloutFixture(t)
	junk := bytes.Repeat([]byte(`{"type":"response_item","payload":{"text":"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"}}`+"\n"), (3*rolloutTailWindow)/80)
	fixture.append(string(junk))
	fixture.record("task_started", "turn-1", "")
	fixture.record("task_complete", "turn-1", "")
	expectActivity(t, fixture.poll(), "idle", nil)
	if fixture.observer.read > rolloutTailWindow {
		t.Fatalf("startup read %d bytes, window is %d", fixture.observer.read, rolloutTailWindow)
	}
	// A large backlog after a stall is rescanned from the tail, not read whole.
	fixture.observer.read = 0
	fixture.append(string(bytes.Repeat(junk, 2)))
	expectActivity(t, fixture.poll(), "unknown", nil)
	if fixture.observer.read > rolloutTailWindow {
		t.Fatalf("follow read %d bytes after a stall", fixture.observer.read)
	}
}

func TestRolloutReplacementOrTruncationRescans(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "turn-0", "")
	fixture.record("task_complete", "turn-0", "")
	fixture.record("task_started", "turn-1", "")
	fixture.poll()
	if err := os.WriteFile(fixture.path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	expectActivity(t, fixture.poll(), "unknown", nil)
	if err := os.Remove(fixture.path); err != nil {
		t.Fatal(err)
	}
	expectActivity(t, fixture.poll(), "unknown", nil)
}

func TestRolloutPollIsThrottled(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "turn-0", "")
	fixture.record("task_complete", "turn-0", "")
	if _, changed := fixture.observer.poll(fixture.now); !changed {
		t.Fatal("first poll did not publish")
	}
	fixture.record("task_started", "turn-1", "")
	if activity, changed := fixture.observer.poll(fixture.now.Add(rolloutPollInterval / 2)); changed || activity.Status != "idle" {
		t.Fatalf("throttled poll = %+v changed=%t", activity, changed)
	}
}

func TestCodexRolloutPathRequiresExactlyOneFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	subject := "123e4567-e89b-12d3-a456-426614174000"
	if _, err := codexRolloutPath(subject); err == nil {
		t.Fatal("missing rollout was located")
	}
	for _, day := range []string{"04", "05"} {
		directory := filepath.Join(home, "sessions", "2026", "10", day)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "rollout-x-"+subject+".jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := codexRolloutPath(subject)
		if day == "04" && err != nil {
			t.Fatalf("single rollout: %v", err)
		}
		if day == "05" && err == nil {
			t.Fatal("ambiguous rollouts were accepted")
		}
	}
}

func TestRolloutIgnoredTerminalRetainsPublishedObservation(t *testing.T) {
	for name, stale := range map[string]string{
		"successful": "task_complete",
		"aborted":    "turn_aborted",
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newRolloutFixture(t)
			fixture.record("task_started", "turn-0", "")
			fixture.record("task_complete", "turn-0", "")
			fixture.poll()
			fixture.record("task_started", "turn-1", "")
			fixture.poll()
			failedAt := fixture.record("task_complete", "turn-1", `,"error":{"message":"failed"}`)
			expectActivity(t, fixture.poll(), "unknown", &failedAt)
			// Old, duplicate or untracked terminals must not replace the known
			// failure or its observation time.
			fixture.record(stale, "turn-1", "")
			fixture.record(stale, "never-started", "")
			activity := fixture.poll()
			expectActivity(t, activity, "unknown", &failedAt)
			if activity.Reason == nil || activity.Reason.Code != "unknown_failure" {
				t.Fatalf("failure reason lost: %+v", activity.Reason)
			}
		})
	}
	t.Run("idle and busy timestamps", func(t *testing.T) {
		fixture := newRolloutFixture(t)
		fixture.record("task_started", "turn-0", "")
		idleAt := fixture.record("task_complete", "turn-0", "")
		expectActivity(t, fixture.poll(), "idle", &idleAt)
		fixture.record("task_complete", "never-started", `,"error":{"message":"x"}`)
		expectActivity(t, fixture.poll(), "idle", &idleAt)
		busyAt := fixture.record("task_started", "turn-1", "")
		expectActivity(t, fixture.poll(), "busy", &busyAt)
		fixture.record("turn_aborted", "never-started", "")
		expectActivity(t, fixture.poll(), "busy", &busyAt)
	})
}

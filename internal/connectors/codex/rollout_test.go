package codex

import (
	"bytes"
	"errors"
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

func writeRolloutFile(t *testing.T, home, day, name, content string, modified time.Time) string {
	t.Helper()
	directory := filepath.Join(home, "sessions", "2026", "10", day)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexRolloutPathTakesTheNewestMatchingFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	subject := "123e4567-e89b-12d3-a456-426614174000"
	base := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	if _, err := codexRolloutPath(subject); err == nil {
		t.Fatal("missing rollout was located")
	}
	writeRolloutFile(t, home, "04", "rollout-x-other-thread.jsonl", "", base.Add(time.Hour))
	older := writeRolloutFile(t, home, "04", "rollout-x-"+subject+".jsonl", "", base)
	if got, err := codexRolloutPath(subject); err != nil || got != older {
		t.Fatalf("single rollout: %q %v", got, err)
	}
	newer := writeRolloutFile(t, home, "05", "rollout-x-"+subject+"_a.jsonl", "", base.Add(time.Minute))
	if got, err := codexRolloutPath(subject); err != nil || got != newer {
		t.Fatalf("newest by modification time: %q %v", got, err)
	}
	// Equal times: the lexically greatest name wins.
	tied := writeRolloutFile(t, home, "05", "rollout-y-"+subject+".jsonl", "", base.Add(time.Minute))
	if got, err := codexRolloutPath(subject); err != nil || got != tied {
		t.Fatalf("tie: %q %v", got, err)
	}
	// A name that only contains the thread after another suffix is not a match.
	writeRolloutFile(t, home, "06", "rollout-z-"+subject+"-copy.jsonl", "", base.Add(time.Hour))
	if got, err := codexRolloutPath(subject); err != nil || got != tied {
		t.Fatalf("unrelated suffix: %q %v", got, err)
	}
}

// The followed rollout is kept while it can be read (R-1); once it is gone the
// next search, at least rolloutSearchSpacing later, moves to the newer file.
func TestRolloutObserverMovesToANewerIdleFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	subject := "123e4567-e89b-12d3-a456-426614174000"
	base := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	line := func(kind, turn, extra string, at time.Time) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":%q,"turn_id":%q%s}}`+"\n", at.Format(time.RFC3339Nano), kind, turn, extra)
	}
	failed := line("task_started", "t0", "", base) + line("task_complete", "t0", `,"error":{"message":"boom"}`, base.Add(time.Second))
	writeRolloutFile(t, home, "04", "rollout-x-"+subject+".jsonl", failed, base)
	observer := newRolloutObserver(subject)
	now := base.Add(time.Hour)
	if activity, _ := observer.poll(now); activity.Reason == nil || activity.Reason.Code != "unknown_failure" {
		t.Fatalf("first status = %+v", activity)
	}
	idle := line("task_started", "t1", "", base.Add(time.Minute)) + line("task_complete", "t1", "", base.Add(2*time.Minute))
	writeRolloutFile(t, home, "05", "rollout-x-"+subject+"_a.jsonl", idle, base.Add(time.Minute))
	now = now.Add(rolloutPollInterval)
	if activity, _ := observer.poll(now); activity.Reason == nil || activity.Reason.Code != "unknown_failure" {
		t.Fatalf("a readable followed file was left: %+v", activity)
	}
	if err := os.Remove(filepath.Join(home, "sessions", "2026", "10", "04", "rollout-x-"+subject+".jsonl")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(rolloutPollInterval)
	if activity, _ := observer.poll(now); activity.Status != "unknown" {
		t.Fatalf("searched again within the spacing: %q", activity.Status)
	}
	now = now.Add(rolloutSearchSpacing)
	if activity, _ := observer.poll(now); activity.Status != "idle" {
		t.Fatalf("after the newer file appeared: %q", activity.Status)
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

// A search looks in the thread's creation day and the days on either side
// first, and in the whole tree only when those hold no match; a missing
// rollout is searched for at most once per rolloutSearchSpacing.
func TestRolloutSearchIsBounded(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	// UUID v7 created 2026-10-05T12:00:00Z.
	created := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	subject := fmt.Sprintf("%08x-%04x-7000-8000-000000000001", uint64(created.UnixMilli())>>16, uint64(created.UnixMilli())&0xffff)
	if got, ok := threadCreated(subject); !ok || !got.Equal(created) {
		t.Fatalf("threadCreated = %v %v", got, ok)
	}
	// A match in a day far from the creation day is found only by the whole-tree search.
	far := writeRolloutFile(t, home, "20", "rollout-x-"+subject+".jsonl", "", created)
	if got, err := codexRolloutPath(subject); err != nil || got != far {
		t.Fatalf("whole-tree fallback = %q %v", got, err)
	}
	// With a match near the creation day, the far one is never looked at.
	near := writeRolloutFile(t, home, "06", "rollout-x-"+subject+"_n.jsonl", "", created.Add(-time.Hour))
	if got, err := codexRolloutPath(subject); err != nil || got != near {
		t.Fatalf("near search = %q %v", got, err)
	}
	if _, ok := threadCreated("123e4567-e89b-12d3-a456-426614174000"); ok {
		t.Fatal("a version 1 ID has no creation time")
	}

	searches := 0
	observer := &rolloutObserver{locate: func() (string, error) { searches++; return "", errors.New("not found") }}
	observer.reset()
	now := created
	for i := 0; i < 61; i++ {
		if activity, _ := observer.poll(now); activity.Status != "unknown" {
			t.Fatalf("status = %q", activity.Status)
		}
		now = now.Add(rolloutPollInterval)
	}
	if searches != 3 {
		t.Fatalf("searches in 61 s = %d, want 3 (at 0, 30 and 60 s)", searches)
	}
}

// The followed path is searched for once. It is searched again, at most once
// per rolloutSearchSpacing, when the file at that path is no longer the same
// file (replaced under the same name), and not while it can still be read (R-1).
func TestRolloutObserverSearchesAgainOnlyWhenTheFollowedFileIsNotTheSameFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	subject := "123e4567-e89b-12d3-a456-426614174000"
	base := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	line := func(kind, turn string, at time.Time) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n", at.Format(time.RFC3339Nano), kind, turn)
	}
	failedLine := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"task_complete","turn_id":"t0","error":{"message":"boom"}}}`+"\n", base.Add(time.Second).Format(time.RFC3339Nano))
	path := writeRolloutFile(t, home, "04", "rollout-x-"+subject+".jsonl", line("task_started", "t0", base)+failedLine, base)
	observer := newRolloutObserver(subject)
	locate, searches := observer.locate, 0
	observer.locate = func() (string, error) { searches++; return locate() }
	now := base.Add(time.Hour)
	for i := 0; i < 5; i++ {
		if activity, _ := observer.poll(now); activity.Reason == nil || activity.Reason.Code != "unknown_failure" {
			t.Fatalf("poll %d: %+v", i, activity)
		}
		now = now.Add(rolloutPollInterval)
	}
	if searches != 1 {
		t.Fatalf("searches while the followed file stayed the same = %d, want 1", searches)
	}
	// The same name now holds another file (a new inode) whose last turn is idle.
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte(line("task_started", "t1", base.Add(time.Minute))+line("task_complete", "t1", base.Add(2*time.Minute))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	now = now.Add(rolloutSearchSpacing)
	if activity, _ := observer.poll(now); activity.Status != "idle" {
		t.Fatalf("replaced file: %+v", activity)
	}
	if searches != 2 {
		t.Fatalf("searches after the replacement = %d, want 2", searches)
	}
	for i := 0; i < 5; i++ {
		now = now.Add(rolloutPollInterval)
		observer.poll(now)
	}
	if searches != 2 {
		t.Fatalf("searches after settling = %d, want 2", searches)
	}
}

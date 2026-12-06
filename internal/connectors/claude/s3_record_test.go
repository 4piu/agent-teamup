package claude

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func s3At(second int) time.Time { return time.Date(2026, 10, 12, 4, 0, second, 0, time.UTC) }

// apply runs one event and returns the published item fields of interest.
func apply(t *testing.T, state *s3State, event s3Event) (running *int64, compaction *struct {
	progress *bool
	finished *time.Time
}, title *string) {
	t.Helper()
	patch, err := applyS3Event(state, event, time.Now().UTC())
	if err != nil {
		t.Fatalf("%+v: %v", event, err)
	}
	if patch.Subagents != nil {
		running = &patch.Subagents.Running
	}
	if patch.Compaction != nil {
		compaction = &struct {
			progress *bool
			finished *time.Time
		}{patch.Compaction.InProgress, patch.Compaction.LastFinishedAt}
	}
	if patch.Title != nil {
		title = patch.Title.Text
	}
	return
}

func TestS3SubagentOrdering(t *testing.T) {
	var state s3State
	count := func(event s3Event) int64 {
		t.Helper()
		running, _, _ := apply(t, &state, event)
		if running == nil {
			return -1
		}
		return *running
	}
	if got := count(s3Event{Event: "SubagentStart", AgentID: "a", At: s3At(10)}); got != 1 {
		t.Fatalf("start a = %d", got)
	}
	if got := count(s3Event{Event: "SubagentStart", AgentID: "a", At: s3At(11)}); got != 1 {
		t.Fatalf("repeated start counted twice: %d", got)
	}
	if got := count(s3Event{Event: "SubagentStop", AgentID: "a", At: s3At(9)}); got != -1 {
		t.Fatalf("a delayed older stop changed the set: %d", got)
	}
	if got := count(s3Event{Event: "SubagentStop", AgentID: "ghost", At: s3At(12)}); got != 0+1 {
		t.Fatalf("an unknown stop changed the count: %d", got)
	}
	if got := count(s3Event{Event: "SubagentStart", AgentID: "ghost", At: s3At(11)}); got != -1 {
		t.Fatalf("an older start after an unknown stop was applied: %d", got)
	}
	if got := count(s3Event{Event: "SubagentStart", AgentID: "b", At: s3At(20)}); got != 2 {
		t.Fatalf("start b = %d", got)
	}
	// A delayed startup reset at 15 stops a (11) but keeps the newer b (20).
	if got := count(s3Event{Event: "SessionStart", Source: "startup", At: s3At(15)}); got != 1 {
		t.Fatalf("delayed reset = %d", got)
	}
	if got := count(s3Event{Event: "SubagentStart", AgentID: "c", At: s3At(14)}); got != -1 {
		t.Fatalf("a start older than the reset was applied: %d", got)
	}
	if got := count(s3Event{Event: "SessionStart", Source: "resume", At: s3At(30)}); got != -1 {
		t.Fatalf("resume reset the set: %d", got)
	}
	if got := count(s3Event{Event: "SessionStart", Source: "clear", At: s3At(31)}); got != -1 {
		t.Fatalf("clear reset the set: %d", got)
	}
	if got := count(s3Event{Event: "SessionStart", Source: "startup", At: s3At(12)}); got != -1 {
		t.Fatalf("an older reset moved the cutoff back: %d", got)
	}
}

func TestS3CompactionInterleavings(t *testing.T) {
	compact := func(state *s3State, event s3Event) (bool, *bool, *time.Time) {
		t.Helper()
		_, item, _ := apply(t, state, event)
		if item == nil {
			return false, nil, nil
		}
		return true, item.progress, item.finished
	}
	var state s3State
	if _, progress, _ := compact(&state, s3Event{Event: "PreCompact", At: s3At(10)}); progress == nil || !*progress {
		t.Fatal("Pre did not record in progress")
	}
	if changed, progress, finished := compact(&state, s3Event{Event: "Stop", At: s3At(12)}); !changed || progress != nil || finished != nil {
		t.Fatalf("boundary after Pre = %v %v %v", changed, progress, finished)
	}
	// A delayed Post(11) records the finish but never regresses progress.
	if changed, progress, finished := compact(&state, s3Event{Event: "PostCompact", At: s3At(11)}); !changed || progress != nil || finished == nil || !finished.Equal(s3At(11)) {
		t.Fatalf("delayed Post = %v %v %v", changed, progress, finished)
	}
	if changed, _, _ := compact(&state, s3Event{Event: "Stop", At: s3At(13)}); changed {
		t.Fatal("a boundary with no compaction in progress published")
	}

	state = s3State{}
	compact(&state, s3Event{Event: "PreCompact", At: s3At(20)})
	if _, progress, finished := compact(&state, s3Event{Event: "PostCompact", At: s3At(18)}); progress == nil || !*progress || finished == nil || !finished.Equal(s3At(18)) {
		t.Fatalf("late old Post after newer Pre = %v %v", progress, finished)
	}
	if _, progress, finished := compact(&state, s3Event{Event: "PostCompact", At: s3At(25)}); progress == nil || *progress || !finished.Equal(s3At(25)) {
		t.Fatalf("Post = %v %v", progress, finished)
	}
	if changed, _, _ := compact(&state, s3Event{Event: "PreCompact", At: s3At(24)}); changed {
		t.Fatal("a delayed Pre older than Post changed progress")
	}
	// Events from inside a subagent never touch the session's compaction.
	if changed, _, _ := compact(&state, s3Event{Event: "PreCompact", AgentID: "sub", At: s3At(40)}); changed {
		t.Fatal("a subagent's PreCompact changed the session's compaction")
	}
}

func TestS3TitlePrecedence(t *testing.T) {
	title := func(state *s3State, event s3Event) string {
		t.Helper()
		_, _, text := apply(t, state, event)
		if text == nil {
			return ""
		}
		return *text
	}
	generated := &transcriptTitle{Kind: "generated", Text: "Generated"}
	var state s3State
	if got := title(&state, s3Event{Event: "SessionStart", Source: "startup", At: s3At(1), TranscriptTitle: generated}); got != "Generated" {
		t.Fatalf("generated-only startup = %q", got)
	}
	if got := title(&state, s3Event{Event: "Stop", At: s3At(2), TranscriptTitle: generated}); got != "" {
		t.Fatalf("an unchanged transcript title re-dated: %q", got)
	}
	if got := title(&state, s3Event{Event: "SessionStart", Source: "resume", At: s3At(3), SessionTitle: "Renamed", TranscriptTitle: generated}); got != "Renamed" {
		t.Fatalf("session_title = %q", got)
	}
	if got := title(&state, s3Event{Event: "Stop", At: s3At(4), TranscriptTitle: generated}); got != "" {
		t.Fatalf("an old transcript title overrode a newer session_title: %q", got)
	}
	custom := &transcriptTitle{Kind: "custom", Text: "Custom"}
	if got := title(&state, s3Event{Event: "Stop", At: s3At(5), TranscriptTitle: custom}); got != "Custom" {
		t.Fatalf("a changed transcript title = %q", got)
	}
	var fresh s3State
	if got := title(&fresh, s3Event{Event: "Stop", At: s3At(6), TranscriptTitle: custom}); got != "Custom" {
		t.Fatalf("first-scan custom = %q", got)
	}
	long := &transcriptTitle{Kind: "generated", Text: strings.Repeat("t", 257)}
	if _, err := applyS3Event(&fresh, s3Event{Event: "Stop", At: s3At(7), TranscriptTitle: long}, time.Now()); err == nil {
		t.Fatal("an over-bound title was not refused")
	}
	if fresh.SeenTitle == nil || *fresh.SeenTitle != *long {
		t.Fatal("a refused title is reported again at every scan")
	}
}

// The newest title cluster wins; within it, custom beats generated.
func TestTranscriptTitleCluster(t *testing.T) {
	meta := func(kind, field, text string) string {
		return `{"type":"` + kind + `","` + field + `":"` + text + `","sessionId":"` + testSessionID + `"}` + "\n"
	}
	user := `{"type":"user","uuid":"u1","sessionId":"` + testSessionID + `"}` + "\n"
	path := writeTranscript(t,
		meta("custom-title", "customTitle", "Old custom"), meta("ai-title", "aiTitle", "Old generated"),
		user, transcriptAssistantLine("2026-10-12T02:01:00Z", "m", "main", false)+"\n",
		meta("custom-title", "customTitle", "Current custom"), meta("ai-title", "aiTitle", "Current generated"), meta("mode", "mode", "x"),
		user)
	_, found, title, err := scanTranscript(path, testSessionID)
	if err != nil || !found || title == nil || title.Kind != "custom" || title.Text != "Current custom" {
		t.Fatalf("title = %+v found %v err %v", title, found, err)
	}
	generatedOnly := writeTranscript(t, user, meta("ai-title", "aiTitle", "Only generated"), transcriptAssistantLine("2026-10-12T02:01:00Z", "m", "main", false)+"\n")
	if _, _, title, _ := scanTranscript(generatedOnly, testSessionID); title == nil || title.Kind != "generated" || title.Text != "Only generated" {
		t.Fatalf("generated-only title = %+v", title)
	}
	other := writeTranscript(t, strings.Replace(meta("custom-title", "customTitle", "Other"), testSessionID, "123e4567-e89b-12d3-a456-426614174999", 1))
	if _, _, title, _ := scanTranscript(other, testSessionID); title != nil {
		t.Fatalf("another session's title = %+v", title)
	}
}

// The hooks record the three items end to end through the session context
// command, and a turn hook with nothing to change writes no state.
func TestSessionContextRecordsS3Items(t *testing.T) {
	root := statusLineProject(t)
	run := func(input string) {
		t.Helper()
		if err := RunSessionContext(strings.NewReader(input), io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	base := `"session_id":"` + testSessionID + `","cwd":` + strconv.Quote(root)
	run(`{` + base + `,"hook_event_name":"SessionStart","source":"startup","session_title":"Named"}`)
	run(`{` + base + `,"hook_event_name":"SubagentStart","agent_id":"sub-1","agent_type":"Explore"}`)
	run(`{` + base + `,"hook_event_name":"PreCompact","trigger":"auto"}`)
	record, found, err := readRuntimeRecord(root, testSessionID)
	if err != nil || !found {
		t.Fatalf("record %v %v", found, err)
	}
	if record.Subagents == nil || record.Subagents.Running != 1 || record.Compaction == nil || record.Compaction.InProgress == nil ||
		!*record.Compaction.InProgress || record.Title == nil || *record.Title.Text != "Named" || *record.Title.Kind != "custom" {
		t.Fatalf("record = %+v %+v %+v", record.Subagents, record.Compaction, record.Title)
	}
	run(`{` + base + `,"hook_event_name":"PostCompact","trigger":"auto"}`)
	run(`{` + base + `,"hook_event_name":"SubagentStop","agent_id":"sub-1","agent_type":"Explore"}`)
	record, _, _ = readRuntimeRecord(root, testSessionID)
	if record.Subagents.Running != 0 || *record.Compaction.InProgress || record.Compaction.LastFinishedAt == nil {
		t.Fatalf("after stop = %+v %+v", record.Subagents, record.Compaction)
	}
	statePath := s3StatePath(root, testSessionID)
	before, _ := readS3State(root, testSessionID)
	run(`{` + base + `,"hook_event_name":"UserPromptSubmit"}`)
	after, _ := readS3State(root, testSessionID)
	if before.ResetAt != after.ResetAt || len(before.Agents) != len(after.Agents) {
		t.Fatalf("a no-op turn hook changed %s", statePath)
	}
}

// A delayed PreCompact older than the latest turn boundary never revives
// "compacting", with or without earlier progress; an older PostCompact still
// records its finish.
func TestS3StaleCompactionStartAfterBoundary(t *testing.T) {
	var state s3State
	apply(t, &state, s3Event{Event: "Stop", At: s3At(20)})
	if _, item, _ := apply(t, &state, s3Event{Event: "PreCompact", At: s3At(15)}); item != nil {
		t.Fatalf("a stale start after a boundary published %+v", item)
	}
	state = s3State{}
	apply(t, &state, s3Event{Event: "PreCompact", At: s3At(10)})
	apply(t, &state, s3Event{Event: "Stop", At: s3At(12)})
	apply(t, &state, s3Event{Event: "Stop", At: s3At(20)})
	if _, item, _ := apply(t, &state, s3Event{Event: "PreCompact", At: s3At(15)}); item != nil {
		t.Fatalf("a stale start revived compacting: %+v", item)
	}
	if _, item, _ := apply(t, &state, s3Event{Event: "PostCompact", At: s3At(16)}); item == nil || item.finished == nil || !item.finished.Equal(s3At(16)) {
		t.Fatalf("an older finish was lost: %+v", item)
	}
}

// An over-long hook title is refused and the transcript title still applies.
func TestS3OverlongSessionTitleFallsBack(t *testing.T) {
	var state s3State
	patch, err := applyS3Event(&state, s3Event{Event: "SessionStart", Source: "startup", At: s3At(1),
		SessionTitle: strings.Repeat("t", 257), TranscriptTitle: &transcriptTitle{Kind: "generated", Text: "Fallback"}}, time.Now())
	if err == nil || patch.Title == nil || *patch.Title.Text != "Fallback" || *patch.Title.Kind != "generated" {
		t.Fatalf("patch %+v err %v", patch.Title, err)
	}
}

// A failed runtime record write keeps the consumed title pending, and the
// next hook publishes it with its original time once the record is usable.
func TestS3FailedRecordWriteKeepsItemsPending(t *testing.T) {
	root := statusLineProject(t)
	if err := os.MkdirAll(eventRecordDirectory(root), 0o700); err != nil {
		t.Fatal(err)
	}
	recordPath := runtimeRecordPath(root, testSessionID)
	if err := os.WriteFile(recordPath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	title := &transcriptTitle{Kind: "generated", Text: "Kept"}
	if err := recordS3Event(root, testSessionID, s3Event{Event: "Stop", At: s3At(1), TranscriptTitle: title}); err == nil {
		t.Fatal("an unreadable runtime record was not reported")
	}
	if err := os.WriteFile(recordPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordS3Event(root, testSessionID, s3Event{Event: "Stop", At: s3At(2), TranscriptTitle: title}); err != nil {
		t.Fatal(err)
	}
	record, _, err := readRuntimeRecord(root, testSessionID)
	if err != nil || record.Title == nil || *record.Title.Text != "Kept" || !record.Title.ObservedAt.Equal(s3At(1)) {
		t.Fatalf("pending title = %+v %v", record.Title, err)
	}
	if state, _ := readS3State(root, testSessionID); state.Pending != nil {
		t.Fatal("pending items were not cleared after the write succeeded")
	}
}

// The subagent map holds the running subagents and at most stoppedAgentsKept
// stopped ones, and stays small in a session that runs many subagents (R-11).
func TestS3SubagentMapIsBounded(t *testing.T) {
	root := statusLineProject(t)
	at := time.Now().UTC().Add(-time.Hour)
	for n := 0; n < 1000; n++ {
		id := fmt.Sprintf("agent-%04d", n)
		at = at.Add(time.Second)
		if err := recordS3Event(root, testSessionID, s3Event{Event: "SubagentStart", AgentID: id, At: at}); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
		if n != 500 { // one subagent keeps running
			if err := recordS3Event(root, testSessionID, s3Event{Event: "SubagentStop", AgentID: id, At: at}); err != nil {
				t.Fatal(err)
			}
		}
	}
	state, err := readS3State(root, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	running, stopped := 0, 0
	for _, agent := range state.Agents {
		if agent.Running {
			running++
		} else {
			stopped++
		}
	}
	if running != 1 || stopped != stoppedAgentsKept {
		t.Fatalf("running %d, stopped %d", running, stopped)
	}
	if info, err := os.Stat(s3StatePath(root, testSessionID)); err != nil || info.Size() > 64<<10 {
		t.Fatalf("state file = %v %v", info, err)
	}
	if _, kept := state.Agents["agent-0999"]; !kept {
		t.Fatal("the most recent stopped subagent was dropped")
	}
	if _, kept := state.Agents["agent-0000"]; kept {
		t.Fatal("the oldest stopped subagent was kept")
	}
}

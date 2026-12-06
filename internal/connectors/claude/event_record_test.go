package claude

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/project"
)

// The record keeps the latest observation: an equal or earlier one, such as
// a hook delayed behind the lock, never replaces it.
func TestEventRecordKeepsTheLatestObservation(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 10, 11, 21, 0, 0, 0, time.UTC)
	write := func(status string, at time.Time) {
		t.Helper()
		if err := writeEventRecord(root, testSessionID, eventRecord{Status: status, ObservedAt: at, Event: status}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() eventRecord {
		t.Helper()
		record, found, err := readEventRecord(root, testSessionID)
		if err != nil || !found {
			t.Fatalf("record = %+v %v %v", record, found, err)
		}
		return record
	}
	write("busy", base.Add(2*time.Second))
	write("idle", base.Add(time.Second))
	if got := read(); got.Status != "busy" {
		t.Fatalf("an earlier observation replaced the record: %+v", got)
	}
	write("idle", base.Add(2*time.Second))
	if got := read(); got.Status != "busy" {
		t.Fatalf("an equal-time observation replaced the record: %+v", got)
	}
	write("idle", base.Add(3*time.Second))
	if got := read(); got.Status != "idle" || !got.ObservedAt.Equal(base.Add(3*time.Second)) {
		t.Fatalf("a later observation did not replace the record: %+v", got)
	}
	if entries, _ := os.ReadDir(eventRecordDirectory(root)); len(entries) != 2 {
		t.Fatalf("record directory = %v, want the record and its lock", entries)
	}
	if err := os.WriteFile(eventRecordPath(root, testSessionID), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := readEventRecord(root, testSessionID); err == nil || found {
		t.Fatal("an invalid record was read as a state")
	}
}

func TestHookEventRecordMapping(t *testing.T) {
	at := time.Date(2026, 10, 11, 21, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		event, source, failure, status, reason string
		recorded                               bool
	}{
		{"SessionStart", "startup", "", "idle", "", true},
		{"SessionStart", "resume", "", "idle", "", true},
		{"SessionStart", "clear", "", "idle", "", true},
		{"SessionStart", "compact", "", "", "", false},
		{"UserPromptSubmit", "", "", "busy", "", true},
		{"Stop", "", "", "idle", "", true},
		{"StopFailure", "", "rate_limit", "unavailable", "rate_limited", true},
		{"PermissionRequest", "", "", "waiting", "waiting_for_user", true},
		{"PreToolUse", "", "", "", "", false},
	} {
		record, ok := hookEventRecord(test.event, test.source, test.failure, at)
		if ok != test.recorded || (ok && (record.Status != test.status || !record.ObservedAt.Equal(at))) {
			t.Errorf("%s/%s = %+v %v", test.event, test.source, record, ok)
		}
		if ok && test.reason != "" && (record.Reason == nil || record.Reason.Code != test.reason) {
			t.Errorf("%s reason = %+v", test.event, record.Reason)
		}
	}
}

// The command hook records in the project that holds its working directory,
// prints the session context only at SessionStart, and ignores subagents and
// directories outside a project.
func TestSessionContextHookRecordsTheLifecycle(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	run := func(input string) string {
		t.Helper()
		var output bytes.Buffer
		if err := RunSessionContext(strings.NewReader(input), &output, io.Discard); err != nil {
			t.Fatal(err)
		}
		return output.String()
	}
	hook := func(event, extra string) string {
		return `{"session_id":"` + testSessionID + `","hook_event_name":"` + event + `","cwd":` + strconv.Quote(root) + extra + `}`
	}
	if output := run(hook("SessionStart", `,"source":"startup"`)); !strings.Contains(output, "Teamup session_id: "+testSessionID) {
		t.Fatalf("SessionStart output = %q", output)
	}
	if record, found, err := readEventRecord(root, testSessionID); err != nil || !found || record.Status != "idle" {
		t.Fatalf("launch record = %+v %v %v", record, found, err)
	}
	if output := run(hook("UserPromptSubmit", "")); output != "" {
		t.Fatalf("UserPromptSubmit printed %q", output)
	}
	if record, _, _ := readEventRecord(root, testSessionID); record.Status != "busy" {
		t.Fatalf("prompt record = %+v", record)
	}
	run(hook("Stop", `,"agent_id":"subagent-1"`))
	if record, _, _ := readEventRecord(root, testSessionID); record.Status != "busy" {
		t.Fatalf("a subagent Stop changed the session's record: %+v", record)
	}
	run(hook("Stop", `,"prompt_id":"`+otherSessionID+`"`))
	if record, _, _ := readEventRecord(root, testSessionID); record.Status != "idle" || record.PromptID != otherSessionID {
		t.Fatalf("root Stop did not retain its prompt identity: %+v", record)
	}
	outside := t.TempDir()
	run(`{"session_id":"` + testSessionID + `","hook_event_name":"Stop","cwd":` + strconv.Quote(outside) + `}`)
	if _, err := os.Stat(filepath.Join(outside, ".teamup")); !os.IsNotExist(err) {
		t.Fatalf("a hook outside a project wrote state: %v", err)
	}
}

// A connector publishes its session's record to the bound room, never
// replaces a newer live observation with it, and stops at teardown.
func TestConnectorFollowsTheEventRecord(t *testing.T) {
	root := t.TempDir()
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	connector.mu.Lock()
	connector.room = room
	connector.mu.Unlock()
	recorded := time.Now().UTC().Add(-time.Minute)
	if err := writeEventRecord(root, testSessionID, eventRecord{Status: "busy", ObservedAt: recorded, Event: "user_prompt_submit"}); err != nil {
		t.Fatal(err)
	}
	connector.followEventRecord(root)
	published := func() []localroom.AgentStatus {
		room.mu.Lock()
		defer room.mu.Unlock()
		return append([]localroom.AgentStatus(nil), room.statuses...)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(published()) == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if got := published(); len(got) != 1 || got[0].Status != "busy" || !got[0].ObservedAt.Equal(recorded) {
		t.Fatalf("published = %+v", got)
	}
	// A newer live hook publishes; an older record written afterwards does not.
	live := time.Now().UTC()
	if err := connector.publishNewerStatus(context.Background(), room, localroom.AgentStatus{Status: "idle", ObservedAt: &live}); err != nil {
		t.Fatal(err)
	}
	if err := writeEventRecord(root, testSessionID, eventRecord{Status: "busy", ObservedAt: live.Add(-time.Second), Event: "user_prompt_submit"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * eventRecordPollInterval)
	if got := published(); len(got) != 2 || got[1].Status != "idle" {
		t.Fatalf("an older record replaced a newer live status: %+v", got)
	}
	done := make(chan error, 1)
	go func() { done <- connector.Close(context.Background()) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("teardown waited on the event-record follower")
	}
}

// An existing record that cannot be read is never replaced: the write
// reports the error and the file keeps its exact content. The command hook
// reports it on diagnostics and still succeeds.
func TestUnusableEventRecordIsKept(t *testing.T) {
	later := time.Date(2026, 10, 11, 23, 0, 0, 0, time.UTC)
	for name, content := range map[string]string{
		"malformed JSON": "{",
		"invalid status": `{"status":"future_status","reason":null,"observed_at":"2026-10-11T21:00:00Z","event":"x"}`,
	} {
		root := t.TempDir()
		path := eventRecordPath(root, testSessionID)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeEventRecord(root, testSessionID, eventRecord{Status: "busy", ObservedAt: later, Event: "user_prompt_submit"}); err == nil {
			t.Errorf("%s: an unusable record was replaced without an error", name)
		}
		if got, _ := os.ReadFile(path); string(got) != content {
			t.Errorf("%s: record content changed to %q", name, got)
		}
	}
	// A read failure (the record path is a directory) is reported and kept.
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(eventRecordPath(root, testSessionID), 0o700); err != nil {
		t.Fatal(err)
	}
	var output, diagnostics bytes.Buffer
	input := `{"session_id":"` + testSessionID + `","hook_event_name":"Stop","cwd":` + strconv.Quote(root) + `}`
	if err := RunSessionContext(strings.NewReader(input), &output, &diagnostics); err != nil || output.Len() != 0 {
		t.Fatalf("hook = %v, output %q", err, output.String())
	}
	if !strings.Contains(diagnostics.String(), "lifecycle record not written") {
		t.Fatalf("the failed record was not reported: %q", diagnostics.String())
	}
	if info, err := os.Stat(eventRecordPath(root, testSessionID)); err != nil || !info.IsDir() {
		t.Fatalf("the unreadable record path was replaced: %v %v", info, err)
	}
}

// A restored idle record is both display and delivery-gate evidence.
func TestRestoredIdleRecordOpensTheSocketGate(t *testing.T) {
	root := t.TempDir()
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := newFixtureOwnPort(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	connector, err := newFixtureOwnConnector(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	connector.mu.Lock()
	connector.room = room
	connector.mu.Unlock()
	if err := writeEventRecord(root, testSessionID, eventRecord{Status: "idle", ObservedAt: time.Now().UTC(), Event: "stop"}); err != nil {
		t.Fatal(err)
	}
	connector.followEventRecord(root)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		room.mu.Lock()
		published := len(room.statuses)
		room.mu.Unlock()
		if published > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	room.mu.Lock()
	statuses := append([]localroom.AgentStatus(nil), room.statuses...)
	room.mu.Unlock()
	if len(statuses) != 1 || statuses[0].Status != "idle" {
		t.Fatalf("published = %+v", statuses)
	}
	if driver.State().Busy {
		t.Fatal("a restored idle record did not open the socket gate")
	}
	_ = connector.Close(context.Background())
}

func TestStartOwnDeliveryReadsSessionStartRecordBeforeReturning(t *testing.T) {
	for _, event := range []string{"session_start_startup", "session_start_resume"} {
		t.Run(event, func(t *testing.T) {
			root := t.TempDir()
			at := time.Now().UTC()
			if err := writeEventRecord(root, testSessionID, eventRecord{Status: "idle", ObservedAt: at, Event: event}); err != nil {
				t.Fatal(err)
			}
			port := newOwnDeliveryPort(testSessionID, "socket", nil)
			room := newDeliveryRoomFor(testSessionID, "mem_claude")
			connector, err := newFixtureOwnConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil }, port)
			if err != nil {
				t.Fatal(err)
			}
			connector.mu.Lock()
			connector.room = room
			connector.recordRoot = root
			connector.mu.Unlock()
			t.Cleanup(func() { _ = connector.Close(context.Background()) })
			if err := connector.startOwnDelivery(room); err != nil {
				t.Fatal(err)
			}
			if port.State().Busy {
				t.Fatalf("startOwnDelivery returned before applying %s", event)
			}
		})
	}
}

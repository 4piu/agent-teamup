package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func candidateThreadID(index int) string {
	return fmt.Sprintf("00000000-0000-7000-8000-%012d", 100+index)
}

func rootThread(id, cwd string, updated int64) codex.ThreadSummary {
	return codex.ThreadSummary{ID: id, SessionID: id, CWD: cwd, UpdatedAt: time.Unix(updated, 0).UTC(), Source: json.RawMessage(`"cli"`)}
}

func codexOnPath(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nprintf 'codex-cli 0.162.1\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func openCodeOnPath(t *testing.T, workspace string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte("#!/bin/sh\nprintf '2.0.22\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	core := filepath.Join(workspace, ".teamup", "bin")
	if err := os.MkdirAll(core, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(core, "teamup-core"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func candidatesResult(t *testing.T, outcome service.Outcome) enrollCandidatesResult {
	t.Helper()
	result, ok := outcome.Result.(enrollCandidatesResult)
	if outcome.Terminal != "succeeded" || !ok {
		t.Fatalf("candidates=%+v", outcome)
	}
	if _, err := time.Parse(time.RFC3339Nano, result.ObservedAt); err != nil {
		t.Fatalf("observed_at=%q", result.ObservedAt)
	}
	return result
}

// listAll follows next_cursor the way the Web UI does while no rows are
// visible: an empty page with a cursor is a page, not the end.
func listAll(t *testing.T, manager *NativeManager, harness string) ([]enrollCandidate, int) {
	t.Helper()
	var rows []enrollCandidate
	var cursor *string
	for calls := 1; calls <= 20; calls++ {
		result := candidatesResult(t, manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: harness, Cursor: cursor}}))
		if result.HarnessID != harness || result.Conversations == nil {
			t.Fatalf("page=%+v", result)
		}
		rows = append(rows, result.Conversations...)
		if result.NextCursor == nil {
			return rows, calls
		}
		cursor = result.NextCursor
	}
	t.Fatal("listing did not end")
	return nil, 0
}

func TestCodexCandidatesPageToCompletionThroughEmptyFilteredPages(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	workspace := t.TempDir()
	manager.config.Workspace = workspace
	codexOnPath(t)
	newer, older := candidateThreadID(1), candidateThreadID(2)
	last := candidateThreadID(3)
	parent := newer
	child := rootThread(candidateThreadID(4), workspace, 50)
	child.ParentThreadID = &parent
	subagent := rootThread(candidateThreadID(5), workspace, 40)
	subagent.Source = json.RawMessage(`{"subAgent":"review"}`)
	withName := rootThread(newer, workspace, 1760000000)
	withName.Name = "Fix flaky attachment test"
	withName.Preview = "ignored when named"
	withPreview := rootThread(older, workspace, 1760000100) // provider order kept, though newer
	withPreview.Preview = "  first\n\tmessage  " + strings.Repeat("é", 300)
	untitled := rootThread(last, workspace, 30)
	next := func(value string) *string { return &value }
	pages := map[string]codex.ThreadListPage{
		"":   {Threads: []codex.ThreadSummary{withName, child, withPreview}, NextCursor: next("c1")},
		"c1": {Threads: []codex.ThreadSummary{rootThread(candidateThreadID(6), workspace+"/sub", 60), rootThread(candidateThreadID(7), filepath.Dir(workspace), 61)}, NextCursor: next("c2")},
		"c2": {Threads: []codex.ThreadSummary{child, subagent}, NextCursor: next("c3")},
		"c3": {Threads: []codex.ThreadSummary{}, NextCursor: next("c4")},
		"c4": {Threads: []codex.ThreadSummary{untitled}},
	}
	var seen []string
	runtime.threadList = func(cwd string, cursor *string) (codex.ThreadListPage, error) {
		key := ""
		if cursor != nil {
			key = *cursor
		}
		if cwd != workspace {
			t.Errorf("thread/list cwd=%q", cwd)
		}
		seen = append(seen, key)
		return pages[key], nil
	}
	rows, calls := listAll(t, manager, "codex")
	if calls != 5 || strings.Join(seen, ",") != ",c1,c2,c3,c4" || runtime.launched != 5 {
		t.Fatalf("calls=%d cursors=%v launches=%d", calls, seen, runtime.launched)
	}
	for _, controller := range runtime.controllers {
		if controller.closed == 0 || controller.startCalls != 0 || controller.resumeCalls != 0 || controller.onboardingCalls != 0 {
			t.Fatalf("probe was not a closed read-only listing: %+v", controller)
		}
	}
	if len(rows) != 3 || rows[0].NativeConversationID != newer || rows[1].NativeConversationID != older || rows[2].NativeConversationID != last {
		t.Fatalf("rows=%+v", rows)
	}
	if rows[0].Title != "Fix flaky attachment test" || rows[0].UpdatedAt != "2025-10-09T08:53:20Z" || rows[0].State != "adoptable" || rows[0].MemberID != nil {
		t.Fatalf("named row=%+v", rows[0])
	}
	if title := rows[1].Title; !strings.HasPrefix(title, "first message éé") || !strings.HasSuffix(title, "…") || utf8.RuneCountInString(title) != maximumCandidateTitleRunes {
		t.Fatalf("preview title=%q", title)
	}
	if rows[2].Title != "" {
		t.Fatalf("untitled row=%+v", rows[2])
	}
}

func TestCodexCandidatesRefuseCursorThatDoesNotAdvance(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	manager.config.Workspace = t.TempDir()
	codexOnPath(t)
	runtime.threadList = func(_ string, cursor *string) (codex.ThreadListPage, error) {
		value := "same"
		return codex.ThreadListPage{Threads: []codex.ThreadSummary{}, NextCursor: &value}, nil
	}
	first := candidatesResult(t, manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "codex"}}))
	if first.NextCursor == nil || *first.NextCursor != "same" {
		t.Fatalf("first=%+v", first)
	}
	outcome := manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "codex", Cursor: first.NextCursor}})
	if outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" || !strings.Contains(outcome.Summary, "same page cursor") {
		t.Fatalf("repeated cursor=%+v", outcome)
	}
	runtime.threadList = func(string, *string) (codex.ThreadListPage, error) {
		huge := strings.Repeat("c", operations.MaximumArgumentsBytes)
		return codex.ThreadListPage{Threads: []codex.ThreadSummary{}, NextCursor: &huge}, nil
	}
	if outcome := manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "codex"}}); outcome.Code != "provider_unavailable" {
		t.Fatalf("unsendable cursor=%+v", outcome)
	}
	runtime.threadList = func(string, *string) (codex.ThreadListPage, error) {
		return codex.ThreadListPage{}, &codex.ControllerError{Kind: codex.ErrorProtocol, Method: "thread/list", Message: "changed format"}
	}
	if outcome := manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "codex"}}); outcome.Code != "provider_unavailable" {
		t.Fatalf("native list failure=%+v", outcome)
	}
}

func TestCodexCandidateStatesComeFromTheStore(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	workspace := manager.config.Profiles["default"].Workspace
	manager.config.Workspace = workspace
	codexOnPath(t)
	enrolled := successfulProjection(t, manager.Enroll(context.Background(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("candidate-enroll"),
		Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: nativeThread},
	}))
	reserving, free := candidateThreadID(8), candidateThreadID(9)
	if _, _, err := state.ReserveBinding(context.Background(), store.BindingReservationRequest{
		CommandID: "cmd_3123456789abcdefghjkmnpqrs", InputDigest: testDigest("candidate-reserve"), Operation: "worker.enroll",
		ProfileID: "default", AdapterID: codex.AdapterID, SubjectNamespace: codex.SubjectNamespace, NativeLocator: reserving,
	}); err != nil {
		t.Fatal(err)
	}
	runtime.threadList = func(string, *string) (codex.ThreadListPage, error) {
		return codex.ThreadListPage{Threads: []codex.ThreadSummary{rootThread(nativeThread, workspace, 3), rootThread(reserving, workspace, 2), rootThread(free, workspace, 1)}}, nil
	}
	states := func() map[string]enrollCandidate {
		result := candidatesResult(t, manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "codex"}}))
		byID := make(map[string]enrollCandidate)
		for _, row := range result.Conversations {
			byID[row.NativeConversationID] = row
		}
		return byID
	}
	rows := states()
	if row := rows[nativeThread]; row.State != "in_room" || row.MemberID == nil || *row.MemberID != nativeMember {
		t.Fatalf("enrolled row=%+v", row)
	}
	if rows[reserving].State != "adding" || rows[reserving].MemberID != nil || rows[free].State != "adoptable" {
		t.Fatalf("rows=%+v", rows)
	}
	if _, _, err := state.AdmitRemoval(context.Background(), "ctl_candidate", enrolled.BindingID, "operator", json.RawMessage(`{"delete_native_session":false}`), nil); err != nil {
		t.Fatal(err)
	}
	if row := states()[nativeThread]; row.State != "removed" || row.MemberID != nil {
		t.Fatalf("removed row=%+v", row)
	}
}

func TestOpenCodeCandidatesPageFilterAndState(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	workspace := manager.config.Profiles["opencode"].Workspace
	manager.config.Workspace = workspace
	openCodeOnPath(t, workspace)
	successfulProjection(t, manager.Enroll(context.Background(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("candidate-opencode-enroll"),
		Input: operations.EnrollInput{HarnessID: "opencode", ProfileID: "opencode", NativeConversationID: openCodeFixtureSession},
	}))
	other := "ses_candidate0123456789abc"
	session := func(id, parent, directory, title string) managedopencode.SessionSummary {
		return managedopencode.SessionSummary{ID: id, ParentID: parent, Title: title, Directory: directory, UpdatedAt: time.UnixMilli(1760000000123).UTC()}
	}
	next := func(value string) *string { return &value }
	pages := map[string]managedopencode.SessionListPage{
		"":   {Sessions: []managedopencode.SessionSummary{session(other, "", workspace, "Review P3b wire draft")}, NextCursor: next("o1")},
		"o1": {Sessions: []managedopencode.SessionSummary{session("ses_childsession0123456789", other, workspace, "child"), session("ses_subfolder0123456789ab", "", workspace+"/sub", "sub")}, NextCursor: next("o2")},
		"o2": {Sessions: []managedopencode.SessionSummary{}, NextCursor: next("o3")},
		"o3": {Sessions: []managedopencode.SessionSummary{session(openCodeFixtureSession, "", workspace, "")}},
	}
	runtime.sessionList = func(cursor *string) (managedopencode.SessionListPage, error) {
		key := ""
		if cursor != nil {
			key = *cursor
		}
		return pages[key], nil
	}
	rows, calls := listAll(t, manager, "opencode")
	if calls != 4 || len(rows) != 2 {
		t.Fatalf("calls=%d rows=%+v", calls, rows)
	}
	if rows[0].NativeConversationID != other || rows[0].Title != "Review P3b wire draft" || rows[0].State != "adoptable" || rows[0].UpdatedAt != "2025-10-09T08:53:20Z" {
		t.Fatalf("adoptable row=%+v", rows[0])
	}
	if rows[1].NativeConversationID != openCodeFixtureSession || rows[1].State != "in_room" || rows[1].MemberID == nil || *rows[1].MemberID != nativeMember || rows[1].Title != "" {
		t.Fatalf("enrolled row=%+v", rows[1])
	}
	pages["o3"] = managedopencode.SessionListPage{Sessions: []managedopencode.SessionSummary{}, NextCursor: next("o3")}
	outcome := manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "opencode", Cursor: next("o3")}})
	if outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" {
		t.Fatalf("repeated OpenCode cursor=%+v", outcome)
	}
}

func TestEnrollCandidatesRefuseAppsWithoutAListing(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	manager.config.Workspace = t.TempDir()
	codexOnPath(t)
	outcome := manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "claude"}})
	if outcome.Terminal != "failed" || outcome.Code != "unsupported_operation" || !strings.Contains(outcome.Summary, "not supported") || runtime.launched != 0 {
		t.Fatalf("claude=%+v launches=%d", outcome, runtime.launched)
	}
	manager.config.Workspace = ""
	if outcome := manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "codex"}}); outcome.Code != "setup_required" || runtime.launched != 0 {
		t.Fatalf("no workspace=%+v", outcome)
	}
}

func TestCopilotCandidatesPageStateAndTimes(t *testing.T) {
	manager, _, runtime := copilotManagerFixture(t)
	workspace := manager.config.Profiles["copilot"].Workspace
	manager.config.Workspace = workspace
	successfulProjection(t, manager.Enroll(context.Background(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("candidate-copilot-enroll"),
		Input: operations.EnrollInput{HarnessID: "copilot", ProfileID: "copilot", NativeConversationID: copilotFixtureSession},
	}))
	workers := len(runtime.controllers)
	next := func(value string) *string { return &value }
	var cwds []string
	runtime.sessionList = func(cwd string, cursor *string) (acp.SessionPage, error) {
		cwds = append(cwds, cwd)
		if cursor == nil {
			return acp.SessionPage{Sessions: []acp.SessionInfo{{ID: copilotFixtureSessionTwo, CWD: cwd, Title: "Review\nthe  wire draft", UpdatedAt: "2026-10-05T01:11:14.786Z"}}, NextCursor: next("c1")}, nil
		}
		return acp.SessionPage{Sessions: []acp.SessionInfo{{ID: copilotFixtureSession, CWD: cwd, UpdatedAt: "2026-10-05T00:33:19Z"}}}, nil
	}
	rows, calls := listAll(t, manager, "copilot")
	if calls != 2 || len(rows) != 2 || runtime.probes != 2 || len(runtime.controllers) != workers {
		t.Fatalf("calls=%d rows=%+v probes=%d workers=%d->%d", calls, rows, runtime.probes, workers, len(runtime.controllers))
	}
	for _, cwd := range cwds {
		if cwd != workspace {
			t.Fatalf("listed cwd=%q", cwd)
		}
	}
	if rows[0].NativeConversationID != copilotFixtureSessionTwo || rows[0].Title != "Review the wire draft" || rows[0].State != "adoptable" || rows[0].UpdatedAt != "2026-10-05T01:11:14Z" {
		t.Fatalf("adoptable row=%+v", rows[0])
	}
	if rows[1].NativeConversationID != copilotFixtureSession || rows[1].State != "in_room" || rows[1].MemberID == nil || *rows[1].MemberID != nativeMember {
		t.Fatalf("enrolled row=%+v", rows[1])
	}
	runtime.sessionList = func(cwd string, _ *string) (acp.SessionPage, error) {
		return acp.SessionPage{Sessions: []acp.SessionInfo{{ID: copilotFixtureSessionTwo, CWD: cwd}}}, nil
	}
	if outcome := manager.EnrollCandidates(context.Background(), EnrollCandidatesRequest{Input: operations.EnrollCandidatesInput{HarnessID: "copilot"}}); outcome.Code != "provider_unavailable" {
		t.Fatalf("timeless row=%+v", outcome)
	}
}

func TestCandidateTitleIsOneBoundedLine(t *testing.T) {
	for input, want := range map[string]string{
		"":                         "",
		"  \n\t ":                  "",
		"Fix\n\nthe  test\x00\x07": "Fix the test",
		"bad \xff utf8":            "bad utf8",
	} {
		if got := candidateTitle(input); got != want {
			t.Fatalf("candidateTitle(%q)=%q want %q", input, got, want)
		}
	}
	long := candidateTitle(strings.Repeat("word ", 100))
	if utf8.RuneCountInString(long) > maximumCandidateTitleRunes || !strings.HasSuffix(long, "word…") {
		t.Fatalf("long title=%q", long)
	}
}

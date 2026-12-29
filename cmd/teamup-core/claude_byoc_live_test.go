//go:build linux

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLiveClaudeBYOCRoundTripAndResume(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_BYOC_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_BYOC_LIVE=1 to run the authenticated Claude BYOC gate")
	}
	claudeBinary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-byoc-live")
	claudeEnvironment := liveClaudeEnvironment(harness)
	var createdNativeSessionID string
	t.Cleanup(func() {
		cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelCleanup()
		purge := exec.CommandContext(cleanupCtx, claudeBinary, "purge", "--yes", projectPath)
		purge.Env = claudeEnvironment
		if purgeErr := purge.Run(); purgeErr != nil {
			retained := harness.root + ".cleanup-failed"
			if renameErr := os.Rename(harness.root, retained); renameErr != nil {
				t.Errorf("purge disposable Claude project for exact session %q at %s: %v; additionally could not retain scratch: %v", createdNativeSessionID, projectPath, purgeErr, renameErr)
				return
			}
			t.Errorf("purge disposable Claude project for exact session %q at %s: %v; retained scratch at %s", createdNativeSessionID, projectPath, purgeErr, retained)
		}
	})
	harness.deferDown(t, projectPath)
	installClaudeConnector(t, harness, projectPath)
	harness.mustRun(t, projectPath, "server", "ensure")

	// Teamup's own records are the oracle; model text is checked last.
	initial, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, projectPath, "members", "--json")),
		[]byte(harness.mustRun(t, projectPath, "channels", "--json")), false)
	if err != nil {
		t.Fatalf("disposable room before attach: %v", err)
	}

	// A fresh chat joins deliberately through the installed /teamup-join
	// command. The model must take session_id from the SessionStart context
	// line, so the project hooks are loaded.
	joined := runClaudeBYOCLive(t, claudeBinary, projectPath, claudeEnvironment, &createdNativeSessionID, true, "/teamup-join")
	if joined.SessionID == "" {
		t.Fatalf("join result has no session ID: %+v", joined)
	}
	joinCalls := int64(countTool(joined.Tools, "mcp__teamup__join"))
	if joinCalls == 0 {
		t.Fatalf("the /teamup-join turn made no join calls: %v", joined.Tools)
	}
	createdNativeSessionID = joined.SessionID
	attached := liveRosterAfterAttach(t, harness, projectPath, initial)
	if members := harness.mustRun(t, projectPath, "members", "--json"); !strings.Contains(members, `"display_name":"Claude `+joined.SessionID[:8]+`"`) {
		t.Fatalf("the joined member is not this Claude session %s:\n%s", joined.SessionID, members)
	}

	joinState := readLiveJoinState(t, projectPath, "claude", joined.SessionID)
	if joinState.Intents < 1 || joinState.Intents > joinCalls || joinState.Revision < 1 {
		t.Fatalf("room join state = %+v after %d native join calls, want 1 to %d intents and a positive revision", joinState, joinCalls, joinCalls)
	}
	t.Logf("native join calls=%d, room join intents=%d, enrollment revision=%d, member=%s",
		joinCalls, joinState.Intents, joinState.Revision, attached.agentID)
	first := runClaudeBYOCLive(t, claudeBinary, projectPath, claudeEnvironment, &createdNativeSessionID, false,
		"Use Teamup tools, passing session_id from the latest 'Teamup session_id' line: call status, inspect room_snapshot, then send exactly CLAUDE_BYOC_LIVE_REPLY to the Owner in global with idempotency_key claude-byoc-live-reply. Do not call join. After send succeeds, reply exactly CLAUDE_BYOC_LIVE_OK.",
		"--resume", joined.SessionID)
	if countTool(first.Tools, "mcp__teamup__send") == 0 {
		t.Fatalf("the resumed send turn made no send calls: %v", first.Tools)
	}
	if first.SessionID != joined.SessionID {
		t.Fatalf("resume changed the native session: joined=%q first=%q", joined.SessionID, first.SessionID)
	}
	if again := liveRosterAfterAttach(t, harness, projectPath, initial); again.agentID != attached.agentID {
		t.Fatalf("a resumed call changed the member: %s -> %s", attached.agentID, again.agentID)
	}
	if after := readLiveJoinState(t, projectPath, "claude", joined.SessionID); after != joinState {
		t.Fatalf("resumed send changed room join state: before=%+v after=%+v", joinState, after)
	}
	history := []byte(harness.mustRun(t, projectPath, "history", "--limit", "20", "--json"))
	if _, err := findLiveMessage(history, "CLAUDE_BYOC_LIVE_REPLY", attached.agentID, attached.globalID, []string{attached.humanID}, nil); err != nil {
		t.Fatalf("first Claude send: %v\n%s", err, history)
	}
	if !finalLineIs(first.Result, "CLAUDE_BYOC_LIVE_OK") {
		t.Fatalf("first Claude result does not end with its marker: %q", first.Result)
	}

	waitForClaudeBYOCOffline(t, harness, projectPath, attached.agentID)
	queuedJSON := harness.mustRun(t, projectPath, "send", "--channel", attached.globalID, "--to", attached.agentID,
		"--text", "CLAUDE_BYOC_INBOX_REQUEST", "--priority", "normal",
		"--idempotency-key", "claude-byoc-offline-normal", "--json")
	var queued struct {
		Message liveMessage `json:"message"`
	}
	if err = json.Unmarshal([]byte(queuedJSON), &queued); err != nil || queued.Message.ID == "" ||
		queued.Message.SenderMemberID != attached.humanID || queued.Message.ChannelID != attached.globalID ||
		len(queued.Message.ReadState) != 1 || queued.Message.ReadState[0].MemberID != attached.agentID ||
		string(queued.Message.ReadState[0].SeenAt) != "null" {
		t.Fatalf("Claude BYOC offline normal input was not admitted from the known human in global with one unread agent: %s, %v", queuedJSON, err)
	}
	requestID := queued.Message.ID

	second := runClaudeBYOCLive(t, claudeBinary, projectPath, claudeEnvironment, &createdNativeSessionID, false,
		"Do not call join. Passing session_id from the latest 'Teamup session_id' line, call Teamup status, then read inbox. Find CLAUDE_BYOC_INBOX_REQUEST and reply to that exact message: call Teamup send in the same channel to its human sender with text exactly CLAUDE_BYOC_RESUME_REPLY, idempotency_key claude-byoc-resume-reply, and reply_to_message_id set to that message's ID. If every tool succeeds, reply exactly CLAUDE_BYOC_RESUME_OK.",
		"--resume", first.SessionID)
	if second.SessionID != first.SessionID {
		t.Fatalf("resume changed the native session: first=%q second=%q", first.SessionID, second.SessionID)
	}
	resumed := liveRosterAfterAttach(t, harness, projectPath, initial)
	if resumed.agentID != attached.agentID {
		t.Fatalf("resume changed the room member: before=%s after=%s", attached.agentID, resumed.agentID)
	}
	history = []byte(harness.mustRun(t, projectPath, "history", "--limit", "20", "--json"))
	request, err := findLiveMessage(history, "CLAUDE_BYOC_INBOX_REQUEST", resumed.humanID, resumed.globalID, []string{resumed.agentID}, nil)
	if err != nil || request.ID != requestID || len(request.ReadState) != 1 || request.ReadState[0].MemberID != resumed.agentID {
		t.Fatalf("resumed inbox history does not contain the admitted request with the agent's read state: %v\n%s", err, history)
	}
	var seenAt string
	if err := json.Unmarshal(request.ReadState[0].SeenAt, &seenAt); err != nil || seenAt == "" {
		t.Fatalf("resumed agent did not read request %s: seen_at=%s, err=%v", requestID, request.ReadState[0].SeenAt, err)
	}
	if _, err := findLiveMessage(history, "CLAUDE_BYOC_RESUME_REPLY", resumed.agentID, resumed.globalID, []string{resumed.humanID}, &requestID); err != nil {
		t.Fatalf("resumed Claude reply: %v\n%s", err, history)
	}
	if after := readLiveJoinState(t, projectPath, "claude", joined.SessionID); after != joinState {
		t.Fatalf("resumed inbox changed room join state: before=%+v after=%+v", joinState, after)
	}
	if !finalLineIs(second.Result, "CLAUDE_BYOC_RESUME_OK") {
		t.Fatalf("resumed Claude result does not end with its marker: %q", second.Result)
	}
	t.Logf("offline request %s was admitted unread and seen at %s by agent %s after resuming session %s",
		requestID, seenAt, resumed.agentID, second.SessionID)
}

// liveRosterAfterAttach requires exactly one BYOC agent and the same single
// human and global channel recorded before the agent attached.
func liveRosterAfterAttach(t *testing.T, harness *runtimeHarness, projectPath string, initial liveRoster) liveRoster {
	t.Helper()
	members := harness.mustRun(t, projectPath, "members", "--json")
	roster, err := decodeLiveRoster([]byte(members),
		[]byte(harness.mustRun(t, projectPath, "channels", "--json")), true)
	if err != nil || roster.humanID != initial.humanID || roster.globalID != initial.globalID {
		t.Fatalf("attached room = %+v, %v; initial = %+v\n%s", roster, err, initial, members)
	}
	return roster
}

func waitForClaudeBYOCOffline(t *testing.T, harness *runtimeHarness, projectPath, memberID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		output := harness.mustRun(t, projectPath, "members", "--json")
		var page struct {
			Members []struct {
				ID       string `json:"id"`
				Presence string `json:"presence"`
			} `json:"members"`
		}
		if err := json.Unmarshal([]byte(output), &page); err != nil {
			t.Fatalf("decode Claude BYOC member state: %v (%s)", err, output)
		}
		for _, member := range page.Members {
			if member.ID == memberID && member.Presence == "offline" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Claude BYOC member %s did not become offline: %s", memberID, output)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// runClaudeBYOCLive runs one bounded Claude -p turn and returns its parsed
// stream: the native tool calls the model made, the result and the session.
// allowJoin false removes the join tool from the run entirely, so a resumed
// phase cannot join again by any key.
func runClaudeBYOCLive(t *testing.T, binary, projectPath string, environment []string, observedSessionID *string, allowJoin bool, prompt string, prefix ...string) claudeStreamRun {
	t.Helper()
	allowed := "mcp__teamup__status,mcp__teamup__room_snapshot,mcp__teamup__inbox,mcp__teamup__send"
	arguments := append([]string{}, prefix...)
	if allowJoin {
		allowed = "mcp__teamup__join," + allowed
	} else {
		arguments = append(arguments, "--disallowedTools", "mcp__teamup__join")
	}
	arguments = append(arguments,
		"-p", "--model", "haiku", "--effort", "low", "--permission-mode", "bypassPermissions",
		// An enforced per-run spend cap; Claude -p has no turn limit flag.
		"--max-budget-usd", "0.25",
		// Load exactly the installed server, independent of the developer's
		// project approvals; a real user approves it interactively instead.
		"--strict-mcp-config", "--mcp-config="+filepath.Join(projectPath, ".mcp.json"),
		// Project settings carry the SessionStart hook that tells the model
		// its session_id, and the /teamup-join command.
		"--setting-sources", "project",
		"--allowedTools", allowed,
		"--output-format", "stream-json", "--verbose", prompt,
	)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, binary, arguments...)
	command.Dir = projectPath
	command.Env = environment
	command.WaitDelay = 10 * time.Second
	output, err := command.CombinedOutput()
	run, parseErr := parseClaudeStream(output)
	for _, result := range run.JoinResults {
		t.Logf("Claude join tool result (%s): %s", result.ID, result.Outcome)
	}
	if run.SessionID != "" {
		*observedSessionID = run.SessionID
	}
	if err != nil {
		t.Fatalf("Claude BYOC live command: %v\n%s", err, tailBytes(output, 8<<10))
	}
	if parseErr != nil {
		t.Fatalf("decode Claude BYOC stream: %v\n%s", parseErr, tailBytes(output, 8<<10))
	}
	return run
}

func tailBytes(data []byte, limit int) []byte {
	if len(data) > limit {
		return data[len(data)-limit:]
	}
	return data
}

func replaceEnvironment(base, overrides []string, names ...string) []string {
	selected := make(map[string]string, len(names))
	for _, name := range names {
		selected[name] = ""
	}
	for _, value := range overrides {
		parts := strings.SplitN(value, "=", 2)
		if len(parts) == 2 {
			if _, ok := selected[parts[0]]; ok {
				selected[parts[0]] = value
			}
		}
	}
	result := make([]string, 0, len(base)+len(selected))
	for _, value := range base {
		name := strings.SplitN(value, "=", 2)[0]
		if _, replaced := selected[name]; !replaced {
			result = append(result, value)
		}
	}
	for _, name := range names {
		if value := selected[name]; value != "" {
			result = append(result, value)
		}
	}
	return result
}

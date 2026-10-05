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
		purge := exec.CommandContext(cleanupCtx, claudeBinary, "project", "purge", "--yes", projectPath)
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

	// Teamup's own records are the oracle; model text is checked last.
	initial, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), false)
	if err != nil {
		t.Fatalf("disposable room before attach: %v", err)
	}

	first := runClaudeBYOCLive(t, claudeBinary, projectPath, claudeEnvironment, &createdNativeSessionID,
		"Use Teamup tools to call status, inspect room_snapshot, then send exactly CLAUDE_BYOC_LIVE_REPLY to the Owner in global with idempotency_key claude-byoc-live-reply. After send succeeds, reply exactly CLAUDE_BYOC_LIVE_OK.")
	if first.SessionID == "" {
		t.Fatalf("first Claude result has no session ID: %+v", first)
	}
	createdNativeSessionID = first.SessionID
	attached := liveRosterAfterAttach(t, harness, projectPath, initial)
	history := []byte(harness.mustRun(t, projectPath, "chat", "history", "--limit", "20", "--json"))
	if _, err := findLiveMessage(history, "CLAUDE_BYOC_LIVE_REPLY", attached.agentID, attached.globalID, []string{attached.humanID}, nil); err != nil {
		t.Fatalf("first Claude send: %v\n%s", err, history)
	}
	if !finalLineIs(first.Result, "CLAUDE_BYOC_LIVE_OK") {
		t.Fatalf("first Claude result does not end with its marker: %q", first.Result)
	}

	waitForClaudeBYOCOffline(t, harness, projectPath, attached.agentID)
	queuedJSON := harness.mustRun(t, projectPath, "chat", "send", "--channel", attached.globalID, "--to", attached.agentID,
		"--text", "CLAUDE_BYOC_INBOX_REQUEST", "--priority", "normal",
		"--idempotency-key", "claude-byoc-offline-normal", "--json")
	var queued struct {
		Message struct {
			ID             string `json:"id"`
			SenderMemberID string `json:"sender_member_id"`
			ChannelID      string `json:"channel_id"`
		} `json:"message"`
		RecipientResults []struct {
			MemberID      string  `json:"recipient_member_id"`
			DeliveryID    *string `json:"delivery_id"`
			Disposition   string  `json:"disposition"`
			QueueLocation *string `json:"queue_location"`
		} `json:"recipient_results"`
	}
	if err = json.Unmarshal([]byte(queuedJSON), &queued); err != nil || queued.Message.ID == "" ||
		queued.Message.SenderMemberID != attached.humanID || queued.Message.ChannelID != attached.globalID ||
		len(queued.RecipientResults) != 1 ||
		queued.RecipientResults[0].MemberID != attached.agentID || queued.RecipientResults[0].DeliveryID == nil ||
		queued.RecipientResults[0].Disposition != "queued" || queued.RecipientResults[0].QueueLocation == nil ||
		*queued.RecipientResults[0].QueueLocation != "teamup" {
		t.Fatalf("Claude BYOC offline normal input was not durably queued from the known human in global: %s, %v", queuedJSON, err)
	}
	requestID := queued.Message.ID

	second := runClaudeBYOCLive(t, claudeBinary, projectPath, claudeEnvironment, &createdNativeSessionID,
		"Call Teamup status, then read inbox. Find CLAUDE_BYOC_INBOX_REQUEST and acknowledge through its accepted sequence. Then reply to that exact message: call Teamup send in the same channel to its human sender with text exactly CLAUDE_BYOC_RESUME_REPLY, idempotency_key claude-byoc-resume-reply, and reply_to_message_id set to that message's ID. If every tool succeeds and native_subject equals this resumed Claude session, reply exactly CLAUDE_BYOC_RESUME_OK.",
		"--resume", first.SessionID)
	if second.SessionID != first.SessionID {
		t.Fatalf("resume changed the native session: first=%q second=%q", first.SessionID, second.SessionID)
	}
	resumed := liveRosterAfterAttach(t, harness, projectPath, initial)
	if resumed.agentID != attached.agentID {
		t.Fatalf("resume changed the room member: before=%s after=%s", attached.agentID, resumed.agentID)
	}
	history = []byte(harness.mustRun(t, projectPath, "chat", "history", "--limit", "20", "--json"))
	if _, err := findLiveMessage(history, "CLAUDE_BYOC_RESUME_REPLY", resumed.agentID, resumed.globalID, []string{resumed.humanID}, &requestID); err != nil {
		t.Fatalf("resumed Claude reply: %v\n%s", err, history)
	}
	if !finalLineIs(second.Result, "CLAUDE_BYOC_RESUME_OK") {
		t.Fatalf("resumed Claude result does not end with its marker: %q", second.Result)
	}
}

// liveRosterAfterAttach requires exactly one BYOC agent and the same single
// human and global channel recorded before the agent attached.
func liveRosterAfterAttach(t *testing.T, harness *runtimeHarness, projectPath string, initial liveRoster) liveRoster {
	t.Helper()
	members := harness.mustRun(t, projectPath, "chat", "members", "--json")
	roster, err := decodeLiveRoster([]byte(members),
		[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), true)
	if err != nil || roster.humanID != initial.humanID || roster.globalID != initial.globalID {
		t.Fatalf("attached room = %+v, %v; initial = %+v\n%s", roster, err, initial, members)
	}
	return roster
}

func waitForClaudeBYOCOffline(t *testing.T, harness *runtimeHarness, projectPath, memberID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		output := harness.mustRun(t, projectPath, "chat", "members", "--json")
		var page struct {
			Members []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"members"`
		}
		if err := json.Unmarshal([]byte(output), &page); err != nil {
			t.Fatalf("decode Claude BYOC member state: %v (%s)", err, output)
		}
		for _, member := range page.Members {
			if member.ID == memberID && member.Status == "offline" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Claude BYOC member %s did not become offline: %s", memberID, output)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type claudeBYOCLiveResult struct {
	Result    string `json:"result"`
	SessionID string `json:"session_id"`
}

func runClaudeBYOCLive(t *testing.T, binary, projectPath string, environment []string, observedSessionID *string, prompt string, prefix ...string) claudeBYOCLiveResult {
	t.Helper()
	arguments := append([]string{}, prefix...)
	arguments = append(arguments,
		"-p", "--model", "haiku", "--effort", "low", "--permission-mode", "bypassPermissions",
		// Load exactly the installed server, independent of the developer's
		// project approvals; a real user approves it interactively instead.
		"--strict-mcp-config", "--mcp-config="+filepath.Join(projectPath, ".mcp.json"),
		"--allowedTools", "mcp__teamup__status,mcp__teamup__room_snapshot,mcp__teamup__inbox,mcp__teamup__acknowledge,mcp__teamup__send",
		"--output-format", "json", prompt,
	)
	command := exec.Command(binary, arguments...)
	command.Dir = projectPath
	command.Env = environment
	output, err := command.CombinedOutput()
	var result claudeBYOCLiveResult
	decodeErr := json.Unmarshal(output, &result)
	if result.SessionID != "" {
		*observedSessionID = result.SessionID
	}
	if err != nil {
		t.Fatalf("Claude BYOC live command: %v\n%s", err, output)
	}
	if decodeErr != nil {
		t.Fatalf("decode Claude BYOC result: %v\n%s", decodeErr, output)
	}
	return result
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

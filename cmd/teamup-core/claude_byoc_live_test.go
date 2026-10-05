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

	first := runClaudeBYOCLive(t, claudeBinary, projectPath, claudeEnvironment, &createdNativeSessionID,
		"Use Teamup tools to call status, inspect room_snapshot, then send exactly CLAUDE_BYOC_LIVE_REPLY to the Owner in global with idempotency_key claude-byoc-live-reply. After send succeeds, reply exactly CLAUDE_BYOC_LIVE_OK.")
	if first.Result != "CLAUDE_BYOC_LIVE_OK" || first.SessionID == "" {
		t.Fatalf("first Claude result = %+v", first)
	}
	createdNativeSessionID = first.SessionID
	history := harness.mustRun(t, projectPath, "chat", "history", "--limit", "20", "--json")
	if !strings.Contains(history, "CLAUDE_BYOC_LIVE_REPLY") {
		t.Fatalf("Claude reply absent from Teamup history: %s", history)
	}
	memberID, channelID := claudeBYOCLiveTargets(t, harness, projectPath, first.SessionID)
	waitForClaudeBYOCOffline(t, harness, projectPath, memberID)
	queuedJSON := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "CLAUDE_BYOC_INBOX_REQUEST", "--priority", "normal",
		"--idempotency-key", "claude-byoc-offline-normal", "--json")
	var queued struct {
		RecipientResults []struct {
			MemberID      string  `json:"recipient_member_id"`
			DeliveryID    *string `json:"delivery_id"`
			Disposition   string  `json:"disposition"`
			QueueLocation *string `json:"queue_location"`
		} `json:"recipient_results"`
	}
	if err = json.Unmarshal([]byte(queuedJSON), &queued); err != nil || len(queued.RecipientResults) != 1 ||
		queued.RecipientResults[0].MemberID != memberID || queued.RecipientResults[0].DeliveryID == nil ||
		queued.RecipientResults[0].Disposition != "queued" || queued.RecipientResults[0].QueueLocation == nil ||
		*queued.RecipientResults[0].QueueLocation != "teamup" {
		t.Fatalf("Claude BYOC offline normal input was not durably queued: %s, %v", queuedJSON, err)
	}

	second := runClaudeBYOCLive(t, claudeBinary, projectPath, claudeEnvironment, &createdNativeSessionID,
		"Call Teamup status, then read inbox. Find CLAUDE_BYOC_INBOX_REQUEST, acknowledge through its accepted sequence, and reply to that exact message in the same channel to its human sender with exactly CLAUDE_BYOC_RESUME_REPLY and idempotency_key claude-byoc-resume-reply. If every tool succeeds and native_subject equals this resumed Claude session, reply exactly CLAUDE_BYOC_RESUME_OK.",
		"--resume", first.SessionID)
	if second.Result != "CLAUDE_BYOC_RESUME_OK" || second.SessionID != first.SessionID {
		t.Fatalf("resumed Claude result = %+v; first = %+v", second, first)
	}
	members := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if strings.Count(members, `"description":"Claude BYOC conversation"`) != 1 ||
		!strings.Contains(members, `"display_name":"Claude `+first.SessionID[:8]+`"`) {
		t.Fatalf("resume did not preserve one Teamup identity: %s", members)
	}
	history = harness.mustRun(t, projectPath, "chat", "history", "--limit", "20", "--json")
	if !strings.Contains(history, "CLAUDE_BYOC_RESUME_REPLY") {
		t.Fatalf("resumed Claude reply absent from Teamup history: %s", history)
	}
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

func claudeBYOCLiveTargets(t *testing.T, harness *runtimeHarness, projectPath, sessionID string) (string, string) {
	t.Helper()
	var members struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if output := harness.mustRun(t, projectPath, "chat", "members", "--json"); json.Unmarshal([]byte(output), &members) != nil {
		t.Fatalf("decode members: %s", output)
	}
	memberID := ""
	for _, member := range members.Members {
		if member.DisplayName == "Claude "+sessionID[:8] {
			memberID = member.ID
		}
	}
	var channels struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if output := harness.mustRun(t, projectPath, "chat", "channels", "--json"); json.Unmarshal([]byte(output), &channels) != nil {
		t.Fatalf("decode channels: %s", output)
	}
	channelID := ""
	for _, channel := range channels.Channels {
		if channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if memberID == "" || channelID == "" {
		t.Fatalf("missing live member/channel: member=%q channel=%q", memberID, channelID)
	}
	return memberID, channelID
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

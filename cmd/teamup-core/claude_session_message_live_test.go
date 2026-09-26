//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/claude"
)

// Run explicitly with TEAMUP_RUN_CLAUDE_SESSION_MESSAGE_LIVE=1. The gate uses
// one disposable Haiku/low background session. It deliberately does not set
// crossSessionInbound=accept: the persistent Teamup MCP child must be accepted
// through Claude's own-child socket rule and exact per-session token.
func TestLiveClaudeNativeSessionMessageDelivery(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_SESSION_MESSAGE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_SESSION_MESSAGE_LIVE=1 to run the authenticated Claude native-session gate")
	}
	if testing.Short() {
		t.Skip("skipping live Claude native-session gate in short mode")
	}
	claudeBinary, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is unavailable")
	}
	originalEnvironment := os.Environ()
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-session-message-live")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "claude", "install")
	settings, err := os.ReadFile(filepath.Join(projectPath, ".claude", "settings.json"))
	if err != nil || strings.Contains(string(settings), "crossSessionInbound") {
		t.Fatalf("native gate must not broaden Claude inbound settings: %v\n%s", err, settings)
	}

	debugLog := filepath.Join(harness.root, "claude-session-message-debug.log")
	name := fmt.Sprintf("teamup-native-%d", os.Getpid())
	start := exec.Command(claudeBinary,
		"--bg", "--name", name, "--model", "haiku", "--effort", "low",
		"--permission-mode", "dontAsk", "--no-chrome", "--setting-sources", "project",
		"--strict-mcp-config", "--mcp-config", filepath.Join(projectPath, ".mcp.json"),
		"--allowedTools", "mcp__teamup__status,Bash(sleep 5)", "--debug-file", debugLog,
		"Call the Teamup status tool once. Then use Bash to run exactly sleep 5. After it completes, reply exactly CLAUDE_NATIVE_READY.",
	)
	start.Dir = projectPath
	start.Env = replaceEnvironment(originalEnvironment, harness.env,
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR")
	output, err := start.CombinedOutput()
	if err != nil {
		t.Fatalf("start Claude native-session gate: %v\n%s", err, output)
	}
	handle := parseClaudeBackgroundHandle(output)
	if handle == "" {
		t.Fatalf("unexpected Claude background output %q", output)
	}
	t.Cleanup(func() {
		stop := exec.Command(claudeBinary, "stop", handle)
		stop.Env = originalEnvironment
		_, _ = stop.CombinedOutput()
		remove := exec.Command(claudeBinary, "rm", handle)
		remove.Env = originalEnvironment
		_, _ = remove.CombinedOutput()
		purge := exec.Command(claudeBinary, "project", "purge", "--yes", projectPath)
		purge.Env = originalEnvironment
		_, _ = purge.CombinedOutput()
	})

	memberID := waitForClaudeMethodMember(t, harness, projectPath, claude.SessionMessageMethodID, 45*time.Second)
	if memberID == "" {
		members, _ := harness.run(projectPath, nil, "chat", "members", "--json")
		snapshot, _ := harness.run(projectPath, nil, "chat", "snapshot", "--json")
		debug, _ := os.ReadFile(debugLog)
		if len(debug) > 8<<10 {
			debug = debug[len(debug)-(8<<10):]
		}
		t.Fatalf("Claude member did not advertise %s\nmembers=%s\nsnapshot=%s\nlogs=%s\ndebug tail=%s",
			claude.SessionMessageMethodID, members, snapshot, claudeBackgroundLogs(claudeBinary, handle, originalEnvironment), debug)
	}
	if !waitForClaudeWorkState(harness, projectPath, `"work_state":"working"`, 15*time.Second) {
		snapshot, _ := harness.run(projectPath, nil, "chat", "snapshot", "--json")
		t.Fatalf("Claude did not expose an active turn before native delivery: %s", snapshot)
	}
	channelID := claudeBYOCLiveChannel(t, harness, projectPath)
	harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Read this native session-message probe.", "--delivery-method", claude.SessionMessageMethodID,
		"--contract-version", "1", "--delivery-arguments", "{}", "--json")

	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		deliveries, runErr := harness.run(projectPath, nil, "chat", "deliveries", "--recipient", memberID, "--state", "succeeded", "--json")
		if runErr == nil && strings.Contains(deliveries, `"method_id":"`+claude.SessionMessageMethodID+`"`) &&
			strings.Contains(deliveries, `"terminal_code":"native_session_message_observed"`) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	deliveries, _ := harness.run(projectPath, nil, "chat", "deliveries", "--recipient", memberID, "--json")
	logs := claudeBackgroundLogs(claudeBinary, handle, originalEnvironment)
	debug, _ := os.ReadFile(debugLog)
	if len(debug) > 8<<10 {
		debug = debug[len(debug)-(8<<10):]
	}
	t.Fatalf("Claude native session message did not complete\ndeliveries=%s\nlogs=%s\ndebug tail=%s", deliveries, logs, debug)
}

func waitForClaudeWorkState(harness *runtimeHarness, projectPath, state string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		snapshot, err := harness.run(projectPath, nil, "chat", "snapshot", "--json")
		if err == nil && strings.Contains(snapshot, state) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func waitForClaudeMethodMember(t *testing.T, harness *runtimeHarness, projectPath, methodID string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		membersOutput, err := harness.run(projectPath, nil, "chat", "members", "--json")
		if err == nil {
			var page struct {
				Members []struct {
					ID          string `json:"id"`
					DisplayName string `json:"display_name"`
				} `json:"members"`
			}
			if json.Unmarshal([]byte(membersOutput), &page) == nil {
				for _, member := range page.Members {
					if !strings.HasPrefix(member.DisplayName, "Claude ") {
						continue
					}
					snapshot, snapshotErr := harness.run(projectPath, nil, "chat", "snapshot", "--json")
					if snapshotErr == nil && strings.Contains(snapshot, member.ID) && strings.Contains(snapshot, methodID) {
						return member.ID
					}
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return ""
}

func claudeBackgroundLogs(claudeBinary, handle string, environment []string) string {
	command := exec.Command(claudeBinary, "logs", handle)
	command.Env = environment
	output, _ := command.CombinedOutput()
	return string(output)
}

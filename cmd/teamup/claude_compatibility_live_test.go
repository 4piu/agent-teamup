//go:build linux

package main

import (
	"context"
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

// Run explicitly with TEAMUP_RUN_CLAUDE_COMPATIBILITY_LIVE=1. The gate uses
// one disposable Haiku/low conversation and a private temporary tmux server.
func TestLiveClaudeTmuxCompatibilityDelivery(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_COMPATIBILITY_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_COMPATIBILITY_LIVE=1 to run the authenticated tmux compatibility gate")
	}
	if testing.Short() {
		t.Skip("skipping live Claude compatibility gate in short mode")
	}
	originalEnvironment := os.Environ()
	claudeBinary, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is unavailable")
	}
	tmuxBinary, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is unavailable")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-compatibility-live")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "claude", "install", "--compatibility-submit", "on")
	promptCapture := installClaudePromptCapture(t, projectPath, harness.root)
	claudeEnvironment := replaceEnvironment(originalEnvironment, harness.env,
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR")

	serverName := fmt.Sprintf("teamup-claude-%d", os.Getpid())
	launcher := filepath.Join(harness.root, "launch-claude-compatibility")
	debugLog := filepath.Join(harness.root, "claude-compatibility-debug.log")
	launcherSource := "#!/bin/sh\n" + claudeBinary +
		" --model haiku --effort low --permission-mode dontAsk --no-chrome --debug-file " + debugLog +
		" --allowedTools mcp__teamup__status --name teamup-compatibility\n" +
		"status=$?\nprintf '\\nCLAUDE_EXIT=%s\\n' \"$status\"\nsleep 300\n"
	if err := os.WriteFile(launcher, []byte(launcherSource), 0o700); err != nil {
		t.Fatal(err)
	}
	start := exec.Command(tmuxBinary, "-L", serverName, "new-session", "-d", "-s", "claude", "-c", projectPath, launcher)
	start.Env = claudeEnvironment
	if output, err := start.CombinedOutput(); err != nil {
		t.Fatalf("start Claude tmux session: %v\n%s", err, output)
	}
	t.Cleanup(func() {
		kill := exec.Command(tmuxBinary, "-L", serverName, "kill-server")
		kill.Env = claudeEnvironment
		_, _ = kill.CombinedOutput()
		purge := exec.Command(claudeBinary, "project", "purge", "--yes", projectPath)
		purge.Env = originalEnvironment
		_, _ = purge.CombinedOutput()
	})
	acceptDisposableClaudeWorkspace(t, tmuxBinary, serverName, claudeEnvironment)
	acceptDisposableClaudeMCP(t, tmuxBinary, serverName, claudeEnvironment)
	waitForClaudeMCPConnection(t, debugLog)
	submitInitialClaudePrompt(t, tmuxBinary, serverName, claudeEnvironment)

	memberID := waitForClaudeCompatibilityMember(t, harness, projectPath, tmuxBinary, serverName, claudeEnvironment, debugLog)
	channelID := claudeBYOCLiveChannel(t, harness, projectPath)
	harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Read this compatibility-delivery probe.", "--delivery-method", claude.CompatibilityMethodID,
		"--contract-version", "1", "--delivery-arguments", "{}", "--json")

	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		output, runErr := harness.run(projectPath, nil, "chat", "deliveries", "--recipient", memberID, "--state", "succeeded", "--json")
		if runErr == nil && strings.Contains(output, `"method_id":"`+claude.CompatibilityMethodID+`"`) &&
			strings.Contains(output, `"terminal_code":"compatibility_prompt_observed"`) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	debug, _ := os.ReadFile(debugLog)
	if len(debug) > 4<<10 {
		debug = debug[len(debug)-(4<<10):]
	}
	capturedPrompt, _ := os.ReadFile(promptCapture)
	if len(capturedPrompt) > 4<<10 {
		capturedPrompt = capturedPrompt[len(capturedPrompt)-(4<<10):]
	}
	deliveries, _ := harness.run(projectPath, nil, "chat", "deliveries", "--recipient", memberID, "--json")
	t.Fatalf("compatibility delivery did not receive its exact hook receipt\n%s\nClaude hook input:\n%s\nClaude debug tail:\n%s",
		captureClaudeTmux(t, tmuxBinary, serverName, claudeEnvironment), capturedPrompt,
		"deliveries: "+deliveries+"\n"+string(debug))
}

func installClaudePromptCapture(t *testing.T, projectPath, scratchRoot string) string {
	t.Helper()
	capturePath := filepath.Join(scratchRoot, "claude-user-prompt-hook.json")
	scriptPath := filepath.Join(scratchRoot, "capture-claude-user-prompt")
	script := "#!/bin/sh\n/usr/bin/tee " + capturePath + " >/dev/null\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(projectPath, ".claude", "settings.json")
	settings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal(settings, &document); err != nil {
		t.Fatal(err)
	}
	hooks := document["hooks"].(map[string]any)
	groups := hooks["UserPromptSubmit"].([]any)
	hooks["UserPromptSubmit"] = append(groups, map[string]any{"hooks": []any{map[string]any{
		"type": "command", "command": scriptPath,
	}}})
	settings, err = json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(settingsPath, append(settings, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return capturePath
}

func waitForClaudeMCPConnection(t *testing.T, debugLog string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		debug, _ := os.ReadFile(debugLog)
		if strings.Contains(string(debug), `MCP server "teamup": Successfully connected`) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	debug, _ := os.ReadFile(debugLog)
	t.Fatalf("Claude Teamup MCP connection did not become ready\n%s", debug)
}

func submitInitialClaudePrompt(t *testing.T, tmuxBinary, serverName string, environment []string) {
	t.Helper()
	command := exec.Command(tmuxBinary, "-L", serverName, "send-keys", "-l", "-t", "claude",
		"Reply exactly CLAUDE_COMPATIBILITY_READY.")
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("type initial Claude prompt: %v\n%s", err, output)
	}
	time.Sleep(100 * time.Millisecond)
	command = exec.Command(tmuxBinary, "-L", serverName, "send-keys", "-t", "claude", "Enter")
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("submit initial Claude prompt: %v\n%s", err, output)
	}
}

func acceptDisposableClaudeMCP(t *testing.T, tmuxBinary, serverName string, environment []string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pane := captureClaudeTmux(t, tmuxBinary, serverName, environment)
		if strings.Contains(pane, "❯ Use this MCP server") {
			time.Sleep(300 * time.Millisecond)
			pane = captureClaudeTmux(t, tmuxBinary, serverName, environment)
			if !strings.Contains(pane, "❯ Use this MCP server") {
				continue
			}
			command := exec.Command(tmuxBinary, "-L", serverName, "send-keys", "-t", "claude", "Enter")
			command.Env = environment
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("confirm disposable Claude MCP server: %v\n%s", err, output)
			}
			return
		}
		if strings.Contains(pane, "❯ Continue without using this MCP server") ||
			strings.Contains(pane, "❯ Use this and all future MCP servers in this project") {
			command := exec.Command(tmuxBinary, "-L", serverName, "send-keys", "-t", "claude", "Up")
			command.Env = environment
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("select disposable Claude MCP server: %v\n%s", err, output)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("Claude MCP consent prompt did not appear\n%s", captureClaudeTmux(t, tmuxBinary, serverName, environment))
}

func acceptDisposableClaudeWorkspace(t *testing.T, tmuxBinary, serverName string, environment []string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pane := captureClaudeTmux(t, tmuxBinary, serverName, environment)
		if strings.Contains(pane, "❯ Yes, I trust this folder") {
			time.Sleep(300 * time.Millisecond)
			pane = captureClaudeTmux(t, tmuxBinary, serverName, environment)
			if !strings.Contains(pane, "❯ Yes, I trust this folder") {
				continue
			}
			command := exec.Command(tmuxBinary, "-L", serverName, "send-keys", "-t", "claude", "Enter")
			command.Env = environment
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("confirm disposable Claude workspace trust: %v\n%s", err, output)
			}
			return
		}
		if strings.Contains(pane, "❯ No, exit") {
			command := exec.Command(tmuxBinary, "-L", serverName, "send-keys", "-t", "claude", "Down")
			command.Env = environment
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("select disposable Claude workspace trust: %v\n%s", err, output)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("Claude workspace trust prompt did not appear\n%s", captureClaudeTmux(t, tmuxBinary, serverName, environment))
}

func waitForClaudeCompatibilityMember(t *testing.T, harness *runtimeHarness, projectPath, tmuxBinary, serverName string, environment []string, debugLog string) string {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		output, err := harness.run(projectPath, nil, "chat", "members", "--json")
		if err == nil {
			var document struct {
				Members []struct {
					ID          string `json:"id"`
					DisplayName string `json:"display_name"`
				} `json:"members"`
			}
			if json.Unmarshal([]byte(output), &document) == nil {
				for _, member := range document.Members {
					if strings.HasPrefix(member.DisplayName, "Claude ") {
						snapshot, snapshotErr := harness.run(projectPath, nil, "chat", "snapshot", "--json")
						if snapshotErr == nil && strings.Contains(snapshot, member.ID) && strings.Contains(snapshot, claude.CompatibilityMethodID) {
							return member.ID
						}
					}
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	debug, _ := os.ReadFile(debugLog)
	if len(debug) > 32<<10 {
		debug = debug[len(debug)-(32<<10):]
	}
	t.Fatalf("Claude compatibility member did not attach\n%s\nClaude debug tail:\n%s", captureClaudeTmux(t, tmuxBinary, serverName, environment), debug)
	return ""
}

func claudeBYOCLiveChannel(t *testing.T, harness *runtimeHarness, projectPath string) string {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "channels", "--json")
	var document struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(output), &document); err != nil {
		t.Fatal(err)
	}
	for _, channel := range document.Channels {
		if channel.Name == "global" {
			return channel.ID
		}
	}
	t.Fatalf("global channel missing: %s", output)
	return ""
}

func captureClaudeTmux(t *testing.T, tmuxBinary, serverName string, environment []string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, tmuxBinary, "-L", serverName, "capture-pane", "-p", "-t", "claude", "-S", "-100")
	command.Env = environment
	output, _ := command.CombinedOutput()
	return string(output)
}

//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Run explicitly with TEAMUP_RUN_CLAUDE_CROSS_SESSION_PROBE=1. This is an
// evidence probe, not a release gate: it records whether Claude's direct
// per-session socket returns a correlated acknowledgement or emits a receiver
// hook that Teamup can use as one.
func TestProbeClaudeDirectCrossSessionSocketReceipt(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_CROSS_SESSION_PROBE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_CROSS_SESSION_PROBE=1 to run the authenticated Claude socket probe")
	}
	if testing.Short() {
		t.Skip("skipping live Claude cross-session probe in short mode")
	}
	claudeBinary, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is unavailable")
	}
	root := t.TempDir()
	socketEvidence := filepath.Join(root, "socket.env")
	hookEvidence := filepath.Join(root, "hooks.jsonl")
	debugLog := filepath.Join(root, "claude-debug.log")
	hookScript := filepath.Join(root, "capture-hook")
	script := "#!/bin/sh\n" +
		"umask 077\n" +
		"printf '%s\\n%s\\n' \"$CLAUDE_CODE_MESSAGING_SOCKET\" \"$CLAUDE_CODE_MESSAGING_TOKEN\" > " + socketEvidence + "\n" +
		"/usr/bin/tee -a " + hookEvidence + " >/dev/null\n"
	if err = os.WriteFile(hookScript, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(map[string]any{
		"crossSessionInbound": "accept",
		"hooks": map[string]any{
			"SessionStart":     []any{commandHook(hookScript)},
			"UserPromptSubmit": []any{commandHook(hookScript)},
			"Stop":             []any{commandHook(hookScript)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Keep the empty MCP config; only drop the parent session's markers.
	claudeEnvironment := claudeChildEnvironment(hostEnvironment)
	sessionID := uuid.NewString()
	name := "teamup-socket-" + strings.ReplaceAll(sessionID[:8], "-", "")
	start := exec.Command(claudeBinary,
		"--bg", "--name", name,
		"--model", "haiku", "--effort", "low", "--permission-mode", "dontAsk", "--no-chrome",
		"--setting-sources", "project", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--settings", string(settings), "--debug-file", debugLog,
		"Reply exactly CLAUDE_SOCKET_READY.",
	)
	start.Dir = root
	start.Env = claudeEnvironment
	output, err := start.CombinedOutput()
	if err != nil {
		t.Fatalf("start disposable Claude background session: %v\n%s", err, output)
	}
	handle := parseClaudeBackgroundHandle(output)
	if handle == "" {
		t.Fatalf("unexpected Claude background output %q", output)
	}
	t.Cleanup(func() {
		stop := exec.Command(claudeBinary, "stop", handle)
		stop.Env = claudeEnvironment
		_, _ = stop.CombinedOutput()
		remove := exec.Command(claudeBinary, "rm", handle)
		remove.Env = claudeEnvironment
		_, _ = remove.CombinedOutput()
		purge := exec.Command(claudeBinary, "project", "purge", "--yes", root)
		purge.Env = claudeEnvironment
		_, _ = purge.CombinedOutput()
	})

	socketPath, token := waitForClaudeSocketEvidence(t, socketEvidence)
	waitForClaudeBackgroundLog(t, claudeBinary, claudeEnvironment, handle, "CLAUDE_SOCKET_READY", 45*time.Second)
	marker := "CLAUDE_SOCKET_DELIVERED_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	reply, writeErr := postClaudeSocket(socketPath, token, "Reply exactly "+marker+".")
	if writeErr != nil {
		t.Fatalf("post direct Claude socket message: %v; response=%q", writeErr, reply)
	}
	waitForClaudeBackgroundLog(t, claudeBinary, claudeEnvironment, handle, marker, 60*time.Second)
	hooks, _ := os.ReadFile(hookEvidence)
	debug, _ := os.ReadFile(debugLog)
	if len(debug) > 8<<10 {
		debug = debug[len(debug)-(8<<10):]
	}
	t.Logf("direct socket response=%q", reply)
	t.Logf("receiver hook evidence=%s", hooks)
	t.Logf("debug tail=%s", debug)
}

func parseClaudeBackgroundHandle(output []byte) string {
	match := regexp.MustCompile(`(?m)^backgrounded · ([0-9a-f]+) ·`).FindSubmatch(output)
	if len(match) != 2 {
		return ""
	}
	return string(match[1])
}

func commandHook(path string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": path}}}
}

func waitForClaudeSocketEvidence(t *testing.T, path string) (string, string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) == 2 && lines[0] != "" && lines[1] != "" {
				socketPath := strings.TrimPrefix(lines[0], "uds:")
				if info, statErr := os.Stat(socketPath); statErr == nil && info.Mode()&os.ModeSocket != 0 {
					return socketPath, lines[1]
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	data, _ := os.ReadFile(path)
	t.Fatalf("Claude socket evidence did not become ready: %q", data)
	return "", ""
}

func waitForClaudeBackgroundLog(t *testing.T, claudeBinary string, environment []string, handle, marker string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		command := exec.CommandContext(ctx, claudeBinary, "logs", handle)
		command.Env = environment
		output, err := command.CombinedOutput()
		cancel()
		last = string(output)
		if err == nil && strings.Contains(last, marker) {
			return last
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("Claude background log did not contain %q\n%s", marker, last)
	return ""
}

func postClaudeSocket(path, token, prompt string) (string, error) {
	connection, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer connection.Close()
	if err = connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return "", err
	}
	auth, _ := json.Marshal(map[string]any{"type": "auth", "token": token})
	message, _ := json.Marshal(map[string]any{
		"type": "user", "message": map[string]any{"role": "user", "content": prompt},
	})
	if _, err = fmt.Fprintf(connection, "%s\n%s\n", auth, message); err != nil {
		return "", err
	}
	var response strings.Builder
	scanner := bufio.NewScanner(connection)
	for scanner.Scan() {
		response.WriteString(scanner.Text())
		response.WriteByte('\n')
	}
	if scanErr := scanner.Err(); scanErr != nil {
		var timeoutError net.Error
		if !errors.As(scanErr, &timeoutError) || !timeoutError.Timeout() {
			return response.String(), scanErr
		}
	}
	return response.String(), nil
}

//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestLiveOpenCodeProjectPluginRoundTripResumeAndIsolation(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_OPENCODE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_OPENCODE_LIVE=1 to run the real zero-cost OpenCode gate")
	}
	if testing.Short() {
		t.Skip("skipping live OpenCode gate in short mode")
	}
	if _, err := exec.LookPath("opencode"); err != nil {
		t.Skip("opencode is not installed")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "opencode-live")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "opencode", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	runOpenCodeLivePrompt(t, harness, projectPath, "OPENCODE_LIVE_FIRST", "first-open-code-message")
	firstSession := newestOpenCodeSession(t, harness, projectPath)
	if countOpenCodeMembers(t, harness, projectPath) != 1 {
		t.Fatal("first OpenCode turn did not create exactly one Teamup agent member")
	}
	runOpenCodeLiveResume(t, harness, projectPath, firstSession, "OPENCODE_LIVE_RESUME", "resume-open-code-message")
	if countOpenCodeMembers(t, harness, projectPath) != 1 {
		t.Fatal("exact OpenCode resume changed Teamup member identity")
	}
	runOpenCodeLivePrompt(t, harness, projectPath, "OPENCODE_LIVE_SECOND", "second-open-code-message")
	if countOpenCodeMembers(t, harness, projectPath) != 2 {
		t.Fatal("two OpenCode native sessions did not remain isolated")
	}
	history := harness.mustRun(t, projectPath, "chat", "history", "--limit", "100", "--json")
	for _, marker := range []string{"OPENCODE_LIVE_FIRST", "OPENCODE_LIVE_RESUME", "OPENCODE_LIVE_SECOND"} {
		if !strings.Contains(history, marker) {
			t.Fatalf("history missing %s: %s", marker, history)
		}
	}

	for _, sessionID := range listOpenCodeSessions(t, harness, projectPath) {
		command := exec.Command("opencode", "session", "delete", "--standalone", sessionID)
		command.Dir = projectPath
		command.Env = replaceEnvironment(harness.env, []string{"PWD=" + projectPath}, "PWD")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("delete OpenCode session %s: %v\n%s", sessionID, err, output)
		}
	}
}

func runOpenCodeLivePrompt(t *testing.T, harness *runtimeHarness, projectPath, marker, key string) {
	t.Helper()
	prompt := "Use teamup.status and teamup.room_snapshot. Find the human member and the global channel, then call teamup.send once with idempotency_key " + key + " and text exactly " + marker + ". Do not modify project files."
	runOpenCodeCommand(t, harness, projectPath, "run", "--standalone", "--model", openCodeLiveModel(), prompt)
}

func runOpenCodeLiveResume(t *testing.T, harness *runtimeHarness, projectPath, sessionID, marker, key string) {
	t.Helper()
	prompt := "Use teamup.status and teamup.room_snapshot, then send the human member text exactly " + marker + " in the global channel with idempotency_key " + key + ". Do not modify project files."
	runOpenCodeCommand(t, harness, projectPath, "run", "--standalone", "--session", sessionID, "--model", openCodeLiveModel(), prompt)
}

func openCodeLiveModel() string {
	if model := os.Getenv("TEAMUP_OPENCODE_LIVE_MODEL"); model != "" {
		return model
	}
	return "opencode/ling-3.0-flash-fin-free"
}

func runOpenCodeCommand(t *testing.T, harness *runtimeHarness, projectPath string, arguments ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "opencode", arguments...)
	command.Dir = projectPath
	// OpenCode 2.0.10 resolves the project from PWD rather than solely from the
	// process working directory. Keep both values aligned so tests and future
	// launchers cannot silently attach a native session to the wrong project.
	command.Env = replaceEnvironment(harness.env, []string{"PWD=" + projectPath}, "PWD")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("opencode %v: %v\nstdout=%s\nstderr=%s", arguments, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func listOpenCodeSessions(t *testing.T, harness *runtimeHarness, projectPath string) []string {
	t.Helper()
	output := runOpenCodeCommand(t, harness, projectPath, "session", "list", "--standalone", "--format", "json")
	var sessions []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(output), &sessions); err != nil {
		t.Fatalf("decode OpenCode sessions: %v; output=%s", err, output)
	}
	result := make([]string, 0, len(sessions))
	for _, session := range sessions {
		if strings.HasPrefix(session.ID, "ses_") {
			result = append(result, session.ID)
		}
	}
	return result
}

func newestOpenCodeSession(t *testing.T, harness *runtimeHarness, projectPath string) string {
	t.Helper()
	sessions := listOpenCodeSessions(t, harness, projectPath)
	if len(sessions) == 0 {
		t.Fatal("OpenCode created no native session")
	}
	return sessions[0]
}

func countOpenCodeMembers(t *testing.T, harness *runtimeHarness, projectPath string) int {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var document struct {
		Members []struct {
			Kind        string `json:"kind"`
			Description string `json:"description"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(output), &document); err != nil {
		t.Fatalf("decode Teamup members: %v; output=%s", err, output)
	}
	count := 0
	for _, member := range document.Members {
		if member.Kind == "agent" && member.Description == "OpenCode project-plugin conversation" {
			count++
		}
	}
	return count
}

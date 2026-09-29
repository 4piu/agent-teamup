//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenCodeBootstrapAndPullOnCallRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping OpenCode connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "opencode-connector")
	harness.deferDown(t, projectPath)
	pluginPath := filepath.Join(projectPath, ".opencode", "plugins", "teamup.js")
	siblingPath := filepath.Join(projectPath, ".opencode", "plugins", "keep.js")
	if err := os.MkdirAll(filepath.Dir(siblingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siblingPath, []byte("// keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dryRun := harness.mustRun(t, projectPath, "connector", "opencode", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only") {
		t.Fatalf("dry run = %s", dryRun)
	}
	if _, err := os.Stat(pluginPath); !os.IsNotExist(err) {
		t.Fatalf("dry run created plugin: %v", err)
	}
	installed := harness.mustRun(t, projectPath, "connector", "opencode", "install")
	if !strings.Contains(installed, "OpenCode connector installed") || !strings.Contains(installed, "auto-discovers") {
		t.Fatalf("install = %s", installed)
	}
	plugin, err := os.ReadFile(pluginPath)
	if err != nil || !bytes.Contains(plugin, []byte(`const teamupExecutable = "teamup";`)) || !bytes.Contains(plugin, []byte(`const expectedTeamupRoomID = "prj_`)) || !bytes.Contains(plugin, []byte("ctx.tool.transform")) || bytes.Contains(plugin, []byte("@opencode/plugin")) {
		t.Fatalf("plugin = %s, %v", plugin, err)
	}
	if repeated := harness.mustRun(t, projectPath, "connector", "opencode", "install"); !strings.Contains(repeated, "0 project file changes") {
		t.Fatalf("repeat install = %s", repeated)
	}
	if diagnostic := harness.mustRun(t, projectPath, "diagnostics", "--json"); !strings.Contains(diagnostic, `"adapter_id":"teamup.opencode"`) || !strings.Contains(diagnostic, `"install_state":"installed"`) {
		t.Fatalf("diagnostics = %s", diagnostic)
	}
	harness.mustRun(t, projectPath, "server", "up", "-d")

	const firstSubject = "ses_0123456789abcdefghijklmnop"
	const secondSubject = "ses_zyxwvutsrqponmlkjihgfedcba"
	firstStatus := runOpenCodeTool(t, harness, projectPath, firstSubject, "status", `{}`)
	firstMember, _ := firstStatus["member_id"].(string)
	if firstMember == "" || firstStatus["native_subject"] != firstSubject || firstStatus["attached"] != true {
		t.Fatalf("first status = %#v", firstStatus)
	}
	secondStatus := runOpenCodeTool(t, harness, projectPath, secondSubject, "status", `{}`)
	if secondStatus["member_id"] == firstMember {
		t.Fatalf("two subjects merged: %#v %#v", firstStatus, secondStatus)
	}
	resumed := runOpenCodeTool(t, harness, projectPath, firstSubject, "status", `{}`)
	if resumed["member_id"] != firstMember {
		t.Fatalf("resume member = %#v, want %s", resumed["member_id"], firstMember)
	}

	snapshot := runOpenCodeTool(t, harness, projectPath, firstSubject, "room_snapshot", `{}`)
	caller := snapshot["caller"].(map[string]any)
	callerID, _ := caller["member_id"].(string)
	ownerID := ""
	for _, raw := range snapshot["members"].([]any) {
		member := raw.(map[string]any)
		if member["kind"] == "human" {
			ownerID, _ = member["id"].(string)
			break
		}
	}
	channels := make([]any, 0, 1)
	for _, raw := range snapshot["cohorts"].([]any) {
		cohort := raw.(map[string]any)
		for _, memberID := range cohort["member_ids"].([]any) {
			if memberID == callerID {
				channels = append(channels, cohort["channel_id"])
				break
			}
		}
	}
	if ownerID == "" || len(channels) == 0 {
		t.Fatalf("snapshot lacks owner/channel: %#v", snapshot)
	}
	sendInput, _ := json.Marshal(map[string]any{
		"idempotency_key": "opencode-live-message", "channel_id": channels[0],
		"recipient_member_ids": []string{ownerID}, "text": "OPENCODE_PULL_ON_CALL_REPLY",
	})
	sent := runOpenCodeTool(t, harness, projectPath, firstSubject, "send", string(sendInput))
	if sent["message_id"] == "" {
		t.Fatalf("send = %#v", sent)
	}
	history := harness.mustRun(t, projectPath, "chat", "history", "--limit", "100", "--json")
	if !strings.Contains(history, "OPENCODE_PULL_ON_CALL_REPLY") {
		t.Fatalf("history = %s", history)
	}

	bad := harness.command(projectPath, nil, "connector", "opencode", "tool", "--session-id", "bad", "--method", "status")
	bad.Stdin = strings.NewReader(`{}`)
	if output, err := bad.CombinedOutput(); err == nil || !strings.Contains(string(output), "session ID is invalid") {
		t.Fatalf("bad identity: err=%v output=%s", err, output)
	}

	uninstalled := harness.mustRun(t, projectPath, "connector", "opencode", "uninstall")
	if !strings.Contains(uninstalled, "OpenCode connector uninstalled") {
		t.Fatalf("uninstall = %s", uninstalled)
	}
	if _, err := os.Stat(pluginPath); !os.IsNotExist(err) {
		t.Fatalf("plugin remains: %v", err)
	}
	if kept, err := os.ReadFile(siblingPath); err != nil || string(kept) != "// keep\n" {
		t.Fatalf("sibling = %q, %v", kept, err)
	}
}

func runOpenCodeTool(t *testing.T, harness *runtimeHarness, projectPath, subject, method, input string) map[string]any {
	t.Helper()
	command := harness.command(projectPath, nil, "connector", "opencode", "tool", "--session-id", subject, "--method", method)
	command.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("OpenCode tool %s: %v\nstderr=%s", method, err, stderr.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode OpenCode tool %s: %v; stdout=%s stderr=%s", method, err, stdout.String(), stderr.String())
	}
	return result
}

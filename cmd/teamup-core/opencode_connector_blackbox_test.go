//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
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
	// Setup files point at the absolute launcher that was invoked (install.md §9 rule 1); name it so the output does not depend on the machine.
	manager := testTeamupManager(t)
	harness.env = append(harness.env, "TEAMUP_MANAGER_EXECUTABLE="+manager)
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
	if err != nil || !bytes.Contains(plugin, []byte(`const teamupExecutable = "`+manager+`";`)) || !bytes.Contains(plugin, []byte(`const expectedTeamupRoomID = "prj_`)) || !bytes.Contains(plugin, []byte("ctx.tool.transform")) || bytes.Contains(plugin, []byte("@opencode/plugin")) {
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
	// The one-shot path is lookup-only: an unjoined session is refused.
	unjoined := harness.command(projectPath, nil, "connector", "opencode", "tool", "--session-id", firstSubject, "--method", "status")
	unjoined.Stdin = strings.NewReader(`{}`)
	if output, err := unjoined.CombinedOutput(); err == nil || !strings.Contains(string(output), "has not joined") {
		t.Fatalf("unjoined one-shot status: err=%v output=%s", err, output)
	}
	client := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
	for i, subject := range []string{firstSubject, secondSubject} {
		body, _ := json.Marshal(map[string]any{"connector_protocol": 1, "adapter_id": "teamup.opencode", "adapter_version": "1", "subject_namespace": "opencode",
			"subject_value": subject, "display_name": "OpenCode " + subject[:8], "idempotency_key": fmt.Sprintf("opencode-join-%d", i)})
		if code, data := client.request(t, http.MethodPost, "/v1/sessions/agent:join", string(body), "", nil); code != http.StatusOK {
			t.Fatalf("join %s: status=%d body=%s", subject, code, data)
		}
	}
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
	ownerID := ""
	for _, raw := range snapshot["members"].([]any) {
		member := raw.(map[string]any)
		if member["kind"] == "human" {
			ownerID, _ = member["id"].(string)
			break
		}
	}
	channels := make([]any, 0, 1)
	for _, raw := range snapshot["channels"].([]any) {
		cohort := raw.(map[string]any)
		for _, memberID := range cohort["cohort_member_ids"].([]any) {
			if memberID == firstMember {
				channels = append(channels, cohort["id"])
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
	message, ok := sent["message"].(map[string]any)
	if !ok || message["id"] == "" {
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
	// Isolated tools emit one JSON string, presented verbatim by the plugin.
	// Snapshot and mutation receipts keep their complete JSON on its first line;
	// any selectively presented instruction changes follow that line.
	var text string
	if err := json.Unmarshal(stdout.Bytes(), &text); err != nil {
		t.Fatalf("decode OpenCode tool %s: %v; stdout=%s stderr=%s", method, err, stdout.String(), stderr.String())
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(strings.SplitN(text, "\n", 2)[0]), &result); err != nil {
		t.Fatalf("decode rendered OpenCode receipt %s: %v; text=%s", method, err, text)
	}
	return result
}

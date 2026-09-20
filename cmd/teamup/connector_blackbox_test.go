//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCodexConnectorBootstrapAndIdentityBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "codex-connector")
	harness.deferDown(t, projectPath)

	dryRun := harness.mustRun(t, projectPath, "connector", "codex", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only") {
		t.Fatalf("dry-run output = %s", dryRun)
	}
	if _, err := os.Stat(filepath.Join(projectPath, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("dry run created config: %v", err)
	}

	installed := harness.mustRun(t, projectPath, "connector", "codex", "install")
	if !strings.Contains(installed, "Codex connector installed") || !strings.Contains(installed, "review it with /hooks") {
		t.Fatalf("install output = %s", installed)
	}
	config, err := os.ReadFile(filepath.Join(projectPath, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	hooks, err := os.ReadFile(filepath.Join(projectPath, ".codex", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(config, []byte(harness.bin)) || !bytes.Contains(hooks, []byte(`"native_subject": "${session_id}"`)) {
		t.Fatalf("installed files are incomplete:\n%s\n%s", config, hooks)
	}
	second := harness.mustRun(t, projectPath, "connector", "codex", "install")
	if !strings.Contains(second, "0 project file changes") {
		t.Fatalf("second install output = %s", second)
	}

	threadID := "123e4567-e89b-12d3-a456-426614174000"
	session := connectCodexMCPProcess(t, harness, projectPath)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{"native_subject": threadID, "source": "startup"},
	})
	if err != nil || result.IsError {
		t.Fatalf("real API attach failed: err=%v result=%+v", err, result)
	}
	membersOutput := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var membersEnvelope struct {
		Members []struct {
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(membersOutput), &membersEnvelope); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, member := range membersEnvelope.Members {
		found = found || member.DisplayName == "Codex "+threadID[:8]
	}
	if !found {
		t.Fatalf("Codex member not found: %s", membersOutput)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}

	uninstalled := harness.mustRun(t, projectPath, "connector", "codex", "uninstall")
	if !strings.Contains(uninstalled, "restart it before attaching Codex") {
		t.Fatalf("running-policy warning missing: %s", uninstalled)
	}
	harness.mustRun(t, projectPath, "server", "down", "--force")
	deniedSession := connectCodexMCPProcess(t, harness, projectPath)
	denied, err := deniedSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{"native_subject": threadID, "source": "resume"},
	})
	if err != nil || !denied.IsError {
		t.Fatalf("unconfigured adapter attach = err %v result %+v", err, denied)
	}
	_ = deniedSession.Close()
}

func connectCodexMCPProcess(t *testing.T, harness *runtimeHarness, projectPath string) *mcp.ClientSession {
	t.Helper()
	command := harness.command(projectPath, nil, "connector", "codex", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "teamup-blackbox", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	return session
}

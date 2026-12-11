//go:build linux

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A tool call can establish the connection once the user approves it.
// Isolate the bootstrap test's recovery tail from its mailbox/queue assertions.
func TestCodexConnectorForegroundRecoveryBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	// Keep the on-demand room alive for the passive member check after recovery.
	harness.env = append(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=30s")
	// Setup files point at the absolute launcher that was invoked; name it so the output does not depend on the machine.
	manager := testTeamupManager(t)
	harness.env = append(harness.env, "TEAMUP_MANAGER_EXECUTABLE="+manager)
	fakeBin := filepath.Join(harness.root, "fake-bin")
	if err := os.Mkdir(fakeBin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	harness.env = append(harness.env, "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	projectPath := harness.newProject(t, "codex-fgr")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "codex", "install")
	config, err := os.ReadFile(filepath.Join(projectPath, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	threadID := "123e4567-e89b-12d3-a456-426614174000"
	writeCodexSessionMeta(t, harness, threadID, `"exec"`)
	session := connectCodexMCPFromInstalledConfig(t, harness, config)
	attached, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{"native_subject": threadID, "source": "startup"},
	})
	if err != nil || attached == nil || attached.IsError {
		encoded, _ := json.Marshal(attached)
		t.Fatalf("initial attach: err=%v result=%s", err, encoded)
	}
	harness.mustRun(t, projectPath, "start")
	joinCodexMCP(t, session, threadID, "fgr-join")
	memberID := ""
	readMember := func() string {
		t.Helper()
		output := harness.mustRun(t, projectPath, "members", "--json")
		var envelope struct {
			Members []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"members"`
		}
		if err := json.Unmarshal([]byte(output), &envelope); err != nil {
			t.Fatal(err)
		}
		count, found := 0, ""
		for _, member := range envelope.Members {
			if member.DisplayName == "Codex "+threadID[:8] {
				count++
				found = member.ID
			}
		}
		if count != 1 || found == "" || (memberID != "" && found != memberID) {
			t.Fatalf("native subject did not remain one stable member (want %q): %s", memberID, output)
		}
		return found
	}
	memberID = readMember()
	initial, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "room_snapshot", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{},
	})
	if err != nil || initial == nil || initial.IsError {
		encoded, _ := json.Marshal(initial)
		t.Fatalf("initial snapshot: err=%v result=%s", err, encoded)
	}
	status := externalStatus(t, harness, projectPath)
	t.Logf("before explicit down: on_demand=%t manual_hold=%t", status.OnDemand, status.ManualHold)
	if !status.OnDemand {
		t.Fatal("foreground recovery fixture requires on-demand enabled")
	}
	harness.mustRun(t, projectPath, "stop", "--force")
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lastResult := ""
	for {
		result, callErr := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "room_snapshot", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{},
		})
		if callErr == nil && result != nil && !result.IsError {
			t.Logf("foreground on-demand recovery succeeded after %s", time.Since(started))
			break
		}
		if result != nil {
			encoded, _ := json.Marshal(result)
			if lastResult == "" {
				t.Logf("first foreground recovery refusal: %s", encoded)
			}
			lastResult = string(encoded)
		}
		if ctx.Err() != nil {
			t.Fatalf("on-demand tool call did not recover within 30s: elapsed=%s err=%v last_result=%s", time.Since(started), callErr, lastResult)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if state := externalStatus(t, harness, projectPath).State; state != "running" {
		t.Fatalf("foreground recovery left server state %q", state)
	}
	readMember()
}

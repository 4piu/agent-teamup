//go:build linux

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A Claude connector that started while the server was down binds on its
// agent's first room call. That call's own result already shows the
// session's recorded activity, never "not reported yet".
func TestClaudeFirstCallAfterServerStartShowsRecordedActivityBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Claude BYOC connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	harness.env = append(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=60s")
	t.Setenv("TEAMUP_TEST_IDLE_TIMEOUT", "60s")
	projectPath := harness.newProject(t, "claude-bind-record")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "claude", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	const sessionID = "123e4567-e89b-12d3-a456-426614174006"
	connect := func() *mcp.ClientSession {
		t.Helper()
		command := harness.command(projectPath, []string{
			"CLAUDE_CODE_SESSION_ID=" + sessionID,
			"CLAUDE_PROJECT_DIR=" + projectPath,
			"TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
		}, "connector", "claude", "mcp")
		client := mcp.NewClient(&mcp.Implementation{Name: "claude-bind-record", Version: "1"}, nil)
		session, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: command}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	first := connect()
	claudeJoinSession(t, first, sessionID)
	_ = first.Close()
	hook := harness.command(projectPath, nil, "connector", "claude", "session-context")
	hook.Stdin = strings.NewReader(`{"session_id":"` + sessionID + `","hook_event_name":"UserPromptSubmit","cwd":"` + projectPath + `"}`)
	if output, err := hook.CombinedOutput(); err != nil {
		t.Fatalf("hook: %v %s", err, output)
	}
	harness.mustRun(t, projectPath, "server", "down", "--force")

	second := connect()
	t.Cleanup(func() { _ = second.Close() })
	harness.mustRun(t, projectPath, "server", "up", "-d")
	result, err := second.CallTool(context.Background(), &mcp.CallToolParams{Name: "room_snapshot", Arguments: map[string]any{"session_id": sessionID}})
	if err != nil || result.IsError {
		t.Fatalf("room_snapshot = %+v, %v", result, err)
	}
	var snapshot struct {
		Members []struct {
			DisplayName string `json:"display_name"`
			Presence    string `json:"presence"`
			Activity    *struct {
				Status     string     `json:"status"`
				ObservedAt *time.Time `json:"observed_at"`
				Historical bool       `json:"historical"`
			} `json:"activity"`
		} `json:"members"`
	}
	text := claudeToolText(result)
	// The first JSON item is the snapshot; whole instruction updates may
	// follow it as separately labelled context in the same text result.
	if err := json.NewDecoder(strings.NewReader(text[strings.Index(text, "{"):])).Decode(&snapshot); err != nil {
		t.Fatalf("snapshot %q: %v", text, err)
	}
	for _, member := range snapshot.Members {
		if member.DisplayName != "Claude "+sessionID[:8] {
			continue
		}
		if member.Presence != "online" || member.Activity == nil || member.Activity.Status != "busy" ||
			member.Activity.ObservedAt == nil || member.Activity.Historical {
			t.Fatalf("first call after server start shows %+v %+v", member.Presence, member.Activity)
		}
		return
	}
	t.Fatalf("Claude member missing from %s", text)
}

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

// Claude's subagent, compaction and title hooks, run as installed, reach the
// member object through the real connector and core.
func TestClaudeHooksReportRuntimeDetailsToTheMemberBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Claude BYOC connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-s3-runtime")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "claude", "install")
	harness.mustRun(t, projectPath, "start")
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	const sessionID = "123e4567-e89b-12d3-a456-426614174007"
	command := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=" + sessionID,
		"CLAUDE_PROJECT_DIR=" + projectPath,
		"TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
	}, "connector", "claude", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-s3-blackbox", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	claudeJoinSession(t, session, sessionID)

	hook := func(fields string) {
		t.Helper()
		run := harness.command(projectPath, nil, "connector", "claude", "session-context")
		run.Stdin = strings.NewReader(`{"session_id":"` + sessionID + `","cwd":"` + projectPath + `",` + fields + `}`)
		if output, err := run.CombinedOutput(); err != nil {
			t.Fatalf("hook %s: %v %s", fields, err, output)
		}
	}
	hook(`"hook_event_name":"SessionStart","source":"startup","session_title":"Release review"`)
	hook(`"hook_event_name":"SubagentStart","agent_id":"sub-1","agent_type":"Explore"`)
	hook(`"hook_event_name":"SubagentStart","agent_id":"sub-2","agent_type":"Plan"`)
	hook(`"hook_event_name":"PreCompact","trigger":"auto"`)

	deadline := time.Now().Add(10 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		var roster struct {
			Members []struct {
				DisplayName string `json:"display_name"`
				Runtime     *struct {
					Subagents *struct {
						Running int `json:"running"`
					} `json:"subagents"`
					Compaction *struct {
						InProgress *bool `json:"in_progress"`
					} `json:"compaction"`
					Title *struct {
						Text *string `json:"text"`
						Kind *string `json:"kind"`
					} `json:"title"`
				} `json:"runtime"`
			} `json:"members"`
		}
		output := harness.mustRun(t, projectPath, "members", "--json")
		if err := json.Unmarshal([]byte(output), &roster); err != nil {
			t.Fatal(err)
		}
		for _, member := range roster.Members {
			if member.DisplayName != "Claude "+sessionID[:8] || member.Runtime == nil {
				continue
			}
			encoded, _ := json.Marshal(member.Runtime)
			last = string(encoded)
			runtime := member.Runtime
			if runtime.Subagents != nil && runtime.Subagents.Running == 2 && runtime.Compaction != nil && runtime.Compaction.InProgress != nil &&
				*runtime.Compaction.InProgress && runtime.Title != nil && runtime.Title.Text != nil && *runtime.Title.Text == "Release review" &&
				runtime.Title.Kind != nil && *runtime.Title.Kind == "custom" {
				table := harness.mustRun(t, projectPath, "members")
				if !strings.Contains(table, "SUBAGENTS") || !strings.Contains(table, "compacting") {
					t.Fatalf("default table lacks the runtime details:\n%s", table)
				}
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("runtime details never reached the member; last runtime = %s", last)
}

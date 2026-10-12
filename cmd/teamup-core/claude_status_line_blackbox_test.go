//go:build linux

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The installed Claude status line, run as Claude runs it, records the
// session's runtime and the real connector publishes it to the member
// object every reader sees; the user's own command still prints.
func TestClaudeStatusLineRuntimeReachesTheMemberBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Claude BYOC connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-status-line")
	harness.deferDown(t, projectPath)
	profile := filepath.Join(harness.root, "claude-profile")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"statusLine":{"type":"command","command":"printf user-line","padding":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	harness.env = append(harness.env, "CLAUDE_CONFIG_DIR="+profile)
	// The installed command names the real manager, as a user's install does.
	if output, err := harness.run(projectPath, []string{"TEAMUP_MANAGER_EXECUTABLE=" + testTeamupManager(t)}, "connector", "claude", "install"); err != nil {
		t.Fatalf("install: %v\n%s", err, output)
	}
	harness.mustRun(t, projectPath, "server", "up", "-d")
	settings, err := os.ReadFile(filepath.Join(projectPath, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		StatusLine struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Padding int    `json:"padding"`
		} `json:"statusLine"`
	}
	if err := json.Unmarshal(settings, &document); err != nil || document.StatusLine.Type != "command" ||
		!strings.HasSuffix(document.StatusLine.Command, " connector claude status-line") || document.StatusLine.Padding != 1 {
		t.Fatalf("installed statusLine = %+v, %v", document.StatusLine, err)
	}
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}

	const sessionID = "123e4567-e89b-12d3-a456-426614174003"
	command := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=" + sessionID,
		"CLAUDE_PROJECT_DIR=" + projectPath,
		"TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
	}, "connector", "claude", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-status-line-blackbox", Version: "1"}, nil)
	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	claudeJoinSession(t, session, sessionID)

	input := `{"session_id":"` + sessionID + `","cwd":"` + projectPath + `","version":"2.1.288",
	"model":{"id":"claude-opus-5-5","display_name":"Opus"},"effort":{"level":"high"},
	"workspace":{"current_dir":"` + projectPath + `","project_dir":"` + projectPath + `"},
	"context_window":{"context_window_size":200000,"current_usage":{"input_tokens":1000,"output_tokens":5,"cache_creation_input_tokens":0,"cache_read_input_tokens":9000}},
	"rate_limits":{"five_hour":{"used_percentage":12,"resets_at":1792368000},"seven_day":{"used_percentage":64,"resets_at":1792800000}}}`
	statusLine := exec.Command("sh", "-c", document.StatusLine.Command)
	statusLine.Dir, statusLine.Env, statusLine.Stdin = projectPath, harness.env, strings.NewReader(input)
	if output, err := statusLine.Output(); err != nil || string(output) != "user-line" {
		t.Fatalf("status line %q printed %q, %v", document.StatusLine.Command, output, err)
	}

	deadline := time.Now().Add(10 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		var roster struct {
			Members []struct {
				DisplayName string `json:"display_name"`
				Runtime     *struct {
					Harness *struct {
						Version string `json:"version"`
					} `json:"harness"`
					Model *struct {
						ID     string `json:"id"`
						Effort string `json:"effort"`
					} `json:"model"`
					Context *struct {
						UsedTokens   int64 `json:"used_tokens"`
						WindowTokens int64 `json:"window_tokens"`
					} `json:"context"`
					Limits []struct {
						Kind        string  `json:"kind"`
						UsedPercent float64 `json:"used_percent"`
					} `json:"limits"`
				} `json:"runtime"`
			} `json:"members"`
		}
		output := harness.mustRun(t, projectPath, "chat", "members", "--json")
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
			kinds := map[string]float64{}
			for _, window := range runtime.Limits {
				kinds[window.Kind] = window.UsedPercent
			}
			if runtime.Harness != nil && runtime.Harness.Version == "2.1.288" && runtime.Model != nil && runtime.Model.ID == "claude-opus-5-5" &&
				runtime.Model.Effort == "high" && runtime.Context != nil && runtime.Context.UsedTokens == 10000 && runtime.Context.WindowTokens == 200000 &&
				len(kinds) == 2 && kinds["five_hour"] == 12 && kinds["weekly"] == 64 {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("Claude runtime never reached the member; last runtime = %s", last)
}

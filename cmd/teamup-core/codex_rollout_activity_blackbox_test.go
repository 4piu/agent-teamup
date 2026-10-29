//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// BYOC Codex activity comes from the thread's native rollout. This drives the
// real connector and core with a model-free rollout the test appends to.
func TestCodexBYOCActivityFollowsNativeRolloutBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	// S1: an attached connector no longer keeps an unused server up, so this
	// activity test needs a server that stays up while it watches the roster.
	harness.env = append(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=30s", "TEAMUP_TEST_IDLE_GRACE=30s") // room.md §5: no hold keeps a starting room up; the grace covers the connector's first attach
	t.Setenv("TEAMUP_TEST_IDLE_TIMEOUT", "30s")
	t.Setenv("TEAMUP_TEST_IDLE_GRACE", "30s")
	projectPath := harness.newProject(t, "codex-rollout-activity")
	harness.deferDown(t, projectPath)

	threadID := "123e4567-e89b-12d3-a456-426614174001"
	writeCodexSessionMeta(t, harness, threadID, `"exec"`)
	rollout := filepath.Join(harness.root, "home", ".codex", "sessions", "2026", "09", "20", "rollout-2026-09-20T00-00-00-"+threadID+".jsonl")
	ordinal := 0
	appendRecord := func(kind, turn string) {
		t.Helper()
		ordinal++
		file, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		line := fmt.Sprintf(`{"timestamp":%q,"ordinal":%d,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano), ordinal, kind, turn)
		if _, err := file.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	// History before attachment: one finished root turn.
	appendRecord("task_started", "turn-0")
	appendRecord("task_complete", "turn-0")

	fakeCodex := filepath.Join(harness.root, "fake-codex")
	if err := os.WriteFile(fakeCodex, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	session := connectCodexMCPProcess(t, harness, projectPath, fakeCodex)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{"native_subject": threadID, "source": "startup"},
	})
	if err != nil || result.IsError {
		encoded, _ := json.Marshal(result)
		t.Fatalf("attach failed: err=%v result=%s", err, encoded)
	}
	joinCodexMCP(t, session, threadID, "rollout-join")

	waitStatus := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		last := ""
		for time.Now().Before(deadline) {
			var roster struct {
				Members []struct {
					DisplayName string `json:"display_name"`
					Presence    string `json:"presence"`
					Activity    *struct {
						Status     string `json:"status"`
						Historical bool   `json:"historical"`
					} `json:"activity"`
				} `json:"members"`
			}
			if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &roster); err != nil {
				t.Fatal(err)
			}
			for _, member := range roster.Members {
				if member.DisplayName == "Codex "+threadID[:8] {
					last = ""
					if member.Presence == "online" && member.Activity != nil && !member.Activity.Historical {
						last = member.Activity.Status
					}
				}
			}
			if last == want {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("Codex roster status = %q, want %q", last, want)
	}
	waitStatus("idle")
	appendRecord("task_started", "turn-1")
	waitStatus("busy")
	appendRecord("turn_aborted", "turn-1")
	waitStatus("idle")
}

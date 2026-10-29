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

// BYOC Codex runtime items come from the thread's native rollout: the header
// before attachment and telemetry appended afterwards both reach the member
// object that every reader sees, through the real connector and core.
func TestCodexBYOCRuntimeFollowsNativeRolloutBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	harness.env = append(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=30s", "TEAMUP_TEST_IDLE_GRACE=30s") // room.md §5: no hold keeps a starting room up; the grace covers the connector's first attach
	t.Setenv("TEAMUP_TEST_IDLE_TIMEOUT", "30s")
	t.Setenv("TEAMUP_TEST_IDLE_GRACE", "30s")
	projectPath := harness.newProject(t, "codex-rollout-runtime")
	harness.deferDown(t, projectPath)

	threadID := "123e4567-e89b-12d3-a456-426614174002"
	directory := filepath.Join(harness.root, "home", ".codex", "sessions", "2026", "09", "20")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(directory, "rollout-2026-09-20T00-00-00-"+threadID+".jsonl")
	stamp := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
	header := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"source":"exec","cli_version":"0.0.0-test","cwd":"/work/fixture","git":{"branch":"fixture-branch"}}}`+"\n", stamp(), threadID)
	if err := os.WriteFile(rollout, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	appendLine := func(kind, payload string) {
		t.Helper()
		file, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if _, err := fmt.Fprintf(file, `{"timestamp":%q,"type":%q,"payload":%s}`+"\n", stamp(), kind, payload); err != nil {
			t.Fatal(err)
		}
	}
	// Before attachment: the turn's model, so it arrives from the tail.
	appendLine("turn_context", `{"model":"gpt-fixture","effort":"high","cwd":"/work/fixture"}`)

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
	joinCodexMCP(t, session, threadID, "rollout-runtime-join")

	type runtime struct {
		Harness *struct {
			ID      string  `json:"id"`
			Version *string `json:"version"`
		} `json:"harness"`
		Model *struct {
			ID         string `json:"id"`
			Historical bool   `json:"historical"`
		} `json:"model"`
		Context *struct {
			UsedTokens   int64  `json:"used_tokens"`
			WindowTokens *int64 `json:"window_tokens"`
		} `json:"context"`
		Limits []struct {
			Kind        string  `json:"kind"`
			UsedPercent float64 `json:"used_percent"`
		} `json:"limits"`
		Branch *struct {
			Name string `json:"name"`
		} `json:"branch"`
	}
	waitRuntime := func(describe string, done func(runtime) bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		last := ""
		for time.Now().Before(deadline) {
			var roster struct {
				Members []struct {
					DisplayName string          `json:"display_name"`
					Runtime     json.RawMessage `json:"runtime"`
				} `json:"members"`
			}
			if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &roster); err != nil {
				t.Fatal(err)
			}
			for _, member := range roster.Members {
				if member.DisplayName != "Codex "+threadID[:8] {
					continue
				}
				last = string(member.Runtime)
				var current runtime
				if json.Unmarshal(member.Runtime, &current) == nil && done(current) {
					return
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("Codex runtime never showed %s; last runtime = %s", describe, last)
	}
	waitRuntime("header and model", func(r runtime) bool {
		return r.Harness != nil && r.Harness.ID == "codex" && r.Harness.Version != nil && *r.Harness.Version == "0.0.0-test" &&
			r.Branch != nil && r.Branch.Name == "fixture-branch" &&
			r.Model != nil && r.Model.ID == "gpt-fixture" && !r.Model.Historical
	})

	appendLine("event_msg", `{"type":"token_count","info":{"last_token_usage":{"total_tokens":1200},"model_context_window":200000},"rate_limits":{"limit_id":"codex","primary":{"used_percent":12,"window_minutes":300},"secondary":{"used_percent":64,"window_minutes":10080,"resets_at":1792368000}}}`)
	waitRuntime("context and both windows", func(r runtime) bool {
		if r.Context == nil || r.Context.UsedTokens != 1200 || r.Context.WindowTokens == nil || *r.Context.WindowTokens != 200000 {
			return false
		}
		kinds := map[string]float64{}
		for _, window := range r.Limits {
			kinds[window.Kind] = window.UsedPercent
		}
		return len(kinds) == 2 && kinds["five_hour"] == 12 && kinds["weekly"] == 64
	})
}

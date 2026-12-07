package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMembersTableKeepsPerItemHistoryAndResetAge(t *testing.T) {
	var member map[string]any
	err := json.Unmarshal([]byte(`{"id":"mem_a","kind":"agent","runtime":{"model":{"id":"gpt-x","effort":"high","observed_at":"2026-10-11T12:00:00Z","source":"codex.rollout.turn_context","historical":false},"context":{"used_tokens":40,"window_tokens":100,"observed_at":"2026-10-11T12:01:00Z","historical":false},"limits":[{"kind":"weekly","used_percent":87,"resets_at":"2026-10-18T00:00:00Z","observed_at":"2026-10-10T12:00:00Z","historical":true}],"branch":{"name":"main","observed_at":"2026-10-09T12:00:00Z","historical":true}}}`), &member)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeHumanMembersAt(&out, []any{member}, time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`gpt-x/high`, `40%`, `last weekly 87% resets in 6d`, `last main`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s: %s", want, out.String())
		}
	}
	if strings.Count(out.String(), "\n") != 2 {
		t.Fatal("runtime split the member line")
	}
	for _, absent := range []string{"2026-10-11T", "codex.rollout", "last gpt-x", "last 40%"} {
		if strings.Contains(out.String(), absent) {
			t.Errorf("table includes detailed evidence or incorrect history: %s", out.String())
		}
	}
}

func TestMembersTableRuntimeDetailsAreIndependentlyHistorical(t *testing.T) {
	now := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	for _, progress := range []any{true, false, nil} {
		for _, historical := range []bool{false, true} {
			member := map[string]any{"kind": "agent", "display_name": "Agent",
				"activity": map[string]any{"status": "idle", "historical": false, "observed_at": now.Format(time.RFC3339Nano)},
				"runtime": map[string]any{
					"subagents":  map[string]any{"running": 0, "historical": historical},
					"compaction": map[string]any{"in_progress": progress, "historical": historical, "observed_at": now.Add(-time.Minute).Format(time.RFC3339Nano)},
					"title":      map[string]any{"text": strings.Repeat("full native title", 10)},
				}}
			var out bytes.Buffer
			if err := writeHumanMembersAt(&out, []any{member}, now); err != nil {
				t.Fatal(err)
			}
			text := out.String()
			if !strings.Contains(text, "SUBAGENTS") || strings.Contains(text, "TITLE") || strings.Contains(text, "native title") {
				t.Fatalf("columns: %s", text)
			}
			if historical && !strings.Contains(text, "last 0") {
				t.Fatalf("lost count history: %s", text)
			}
			if progress == true || progress == nil {
				want := "compacting"
				if progress == nil {
					want = "compaction state unknown"
				}
				if historical {
					want = "last " + want
				}
				if !strings.Contains(text, want+"; seen 1m ago") {
					t.Fatalf("independent compaction date/history: %s", text)
				}
			} else if strings.Contains(text, "compacting") || strings.Contains(text, "compaction state") {
				t.Fatalf("finished shown running: %s", text)
			}
			if strings.Contains(text, "last idle") || strings.Count(text, "\n") != 2 {
				t.Fatalf("activity redated or row split: %s", text)
			}
		}
	}
}

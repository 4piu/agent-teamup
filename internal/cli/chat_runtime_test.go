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

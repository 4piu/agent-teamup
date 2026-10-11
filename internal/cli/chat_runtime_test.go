package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestMembersCompactRuntimeKeepsPerItemHistoryAndTimes(t *testing.T) {
	var member map[string]any
	err := json.Unmarshal([]byte(`{"id":"mem_a","kind":"agent","runtime":{"model":{"id":"gpt-x","effort":"high","observed_at":"2026-10-11T12:00:00Z","source":"codex.rollout.turn_context","historical":false},"context":{"used_tokens":40,"window_tokens":100,"observed_at":"2026-10-11T12:01:00Z","historical":false},"limits":[{"kind":"weekly","used_percent":87,"resets_at":"2026-10-18T00:00:00Z","observed_at":"2026-10-10T12:00:00Z","historical":true}],"branch":{"name":"main","observed_at":"2026-10-09T12:00:00Z","historical":true}}}`), &member)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeHumanMembers(&out, []any{member}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`model="gpt-x"/"high"@2026-10-11T12:00:00Z[codex.rollout.turn_context]`, `context=40%`, `last_limit=weekly:87% reset=2026-10-18T00:00:00Z@2026-10-10T12:00:00Z`, `last_branch="main"@2026-10-09T12:00:00Z`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s: %s", want, out.String())
		}
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatal("runtime split the member line")
	}
}

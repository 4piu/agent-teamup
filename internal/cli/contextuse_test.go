package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A-4: worker observations take precedence over owner-run observations, while
// branch, subagents and the compaction suffix still belong to runtime.
func TestContextuseManagedMemberCells(t *testing.T) {
	states := []struct{ state, sub, activity string }{
		{"starting", "", "starting"}, {"recovering", "", "recovering"},
		{"limited", "", "limited"}, {"stopped", "", "stopped"},
		{"needs_you", "", "needs you"}, {"running", "busy", "working"},
		{"running", "idle", "idle"},
	}
	contexts := []struct{ raw, want string }{
		{`{"used_tokens":15704,"window_tokens":258400}`, "6%"},
		{`{"used_tokens":15704,"window_tokens":null}`, "15.7k tok"},
		{"null", "-"},
	}
	for _, s := range states {
		for _, c := range contexts {
			for _, effort := range []string{"null", `"medium"`} {
				t.Run(s.state+"/"+s.sub+"/"+c.want+"/"+effort, func(t *testing.T) {
					var worker map[string]any
					if err := json.Unmarshal([]byte(`{"model":"gpt-x","effort":`+effort+`,"context":`+c.raw+`,"limits":[]}`), &worker); err != nil {
						t.Fatal(err)
					}
					worker["state"], worker["sub_state"] = s.state, s.sub
					member := map[string]any{"display_name": "Worker", "kind": "agent", "control_mode": "managed", "worker": worker,
						"activity": map[string]any{"status": "busy", "observed_at": "2026-11-06T00:00:00Z"},
						"runtime":  map[string]any{"model": map[string]any{"id": "stale-model"}, "context": map[string]any{"used_tokens": float64(99), "window_tokens": float64(100)}, "branch": map[string]any{"name": "feature"}, "subagents": map[string]any{"running": float64(2)}, "compaction": map[string]any{"in_progress": true}},
					}
					var out bytes.Buffer
					if err := writeHumanMembersAt(&out, []any{member}, time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)); err != nil {
						t.Fatal(err)
					}
					lines := strings.Split(strings.TrimSpace(out.String()), "\n")
					model := "gpt-x"
					if effort != "null" {
						model += "/medium"
					}
					// Use header column boundaries to compare whole cells, including spaces.
					head, row := lines[0], lines[1]
					for _, check := range []struct{ name, next, want string }{
						{"ACTIVITY", "MODEL", s.activity + "; compacting"}, {"MODEL", "CONTEXT", model},
						{"CONTEXT", "LIMITS", c.want}, {"LIMITS", "BRANCH", ""}, {"BRANCH", "SUBAGENTS", "feature"}, {"SUBAGENTS", "LAST ONLINE", "2"},
					} {
						start, end := strings.Index(head, check.name), strings.Index(head, check.next)
						if got := strings.TrimSpace(row[start:end]); got != check.want {
							t.Errorf("%s = %q, want %q\n%s", check.name, got, check.want, out.String())
						}
					}
				})
			}
		}
	}
}

func TestContextuseNoWorkerKeepsRuntimeCells(t *testing.T) {
	member := map[string]any{"display_name": "Worker", "kind": "agent", "control_mode": "managed", "runtime": map[string]any{"model": map[string]any{"id": "existing"}, "context": map[string]any{"used_tokens": float64(50), "window_tokens": float64(100)}}}
	var out bytes.Buffer
	if err := writeHumanMembersAt(&out, []any{member}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "existing") || !strings.Contains(out.String(), "50%") {
		t.Fatal(out.String())
	}
}

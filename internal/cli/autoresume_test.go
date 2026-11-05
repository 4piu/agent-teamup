package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestManagedLimitsCellAndBadge(t *testing.T) {
	now := time.Date(2026, 11, 5, 22, 0, 0, 0, time.UTC)
	windows := []any{map[string]any{"kind": "five_hour", "window_minutes": float64(300), "used_percent": float64(6), "resets_at": now.Add(2 * time.Hour).Format(time.RFC3339), "historical": true}}
	cell := RuntimeLimitsCell(windows, now)
	if !strings.Contains(cell, "5h 6%") || !strings.Contains(cell, "last") || !strings.Contains(cell, "resets in 2h") {
		t.Fatal(cell)
	}
	if RuntimeLimitsCell(nil, now) != "" {
		t.Fatal("empty limits cell")
	}
	var out bytes.Buffer
	if err := writeHumanMembersAt(&out, []any{map[string]any{"kind": "agent", "membership": "active", "display_name": "Claude", "control_mode": "managed", "worker": map[string]any{"state": "limited", "limits": windows}}}, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "limited") || !strings.Contains(out.String(), "5h 6%") {
		t.Fatal(out.String())
	}
}

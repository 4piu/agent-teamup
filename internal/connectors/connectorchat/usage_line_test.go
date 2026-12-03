package connectorchat

import (
	"encoding/json"
	"strings"
	"testing"
)

func usageText(s string) *string { return &s }

// AT-485 A-2: the line's text, byte for byte.
func TestUsageLineFormat(t *testing.T) {
	reset := "2026-12-03T14:00:00Z"
	cases := []struct {
		name  string
		entry UsageEntry
		want  string
	}{
		{"weekly", UsageEntry{App: "Claude", BucketID: "claude", Slot: "seven_day", Kind: "weekly", WindowMinutes: 10080, UsedPercent: 85, ResetsAt: &reset},
			"Usage: Claude weekly limit 85% used, resets 2026-12-03 14:00 UTC."},
		{"five hour, no reset", UsageEntry{App: "Codex", BucketID: "codex", Slot: "primary", Kind: "five_hour", WindowMinutes: 300, UsedPercent: 80},
			"Usage: Codex 5-hour limit 80% used."},
		{"other, days", UsageEntry{App: "OpenCode Go", BucketID: "opencode-go", Slot: "monthly", Kind: "other", WindowMinutes: 43200, UsedPercent: 100, ResetsAt: &reset},
			"Usage: OpenCode Go 30-day limit 100% used, resets 2026-12-03 14:00 UTC."},
		{"other, hours", UsageEntry{App: "Copilot", BucketID: "copilot", Slot: "x", Kind: "other", WindowMinutes: 120, UsedPercent: 90},
			"Usage: Copilot 2-hour limit 90% used."},
		{"other, minutes", UsageEntry{App: "Copilot", BucketID: "copilot", Slot: "x", Kind: "other", WindowMinutes: 90, UsedPercent: 90},
			"Usage: Copilot 90-minute limit 90% used."},
		{"model group", UsageEntry{App: "Antigravity", BucketID: "antigravity.claude-and-gpt-models", BucketLabel: usageText("Claude and GPT models"), Slot: "weekly", Kind: "weekly", WindowMinutes: 10080, UsedPercent: 91, ResetsAt: &reset},
			"Usage: Antigravity weekly (Claude/GPT) limit 91% used, resets 2026-12-03 14:00 UTC."},
		{"model group without a label", UsageEntry{App: "Antigravity", BucketID: "antigravity.gemini", Slot: "weekly", Kind: "weekly", WindowMinutes: 10080, UsedPercent: 91},
			"Usage: Antigravity weekly (gemini) limit 91% used."},
		{"reset in another zone is written in UTC", UsageEntry{App: "Claude", BucketID: "claude", Slot: "s", Kind: "weekly", WindowMinutes: 10080, UsedPercent: 82, ResetsAt: usageText("2026-12-03T23:30:00+02:00")},
			"Usage: Claude weekly limit 82% used, resets 2026-12-03 21:30 UTC."},
	}
	for _, c := range cases {
		got, err := UsageLine(c.entry)
		if err != nil || got != c.want {
			t.Fatalf("%s: %q, %v\nwant %q", c.name, got, err, c.want)
		}
	}
	if _, err := UsageLine(UsageEntry{App: "Claude", Kind: "weekly", WindowMinutes: 1, ResetsAt: usageText("soon")}); err == nil {
		t.Fatal("an unreadable reset time is refused")
	}
}

func usageEntries(n int) []UsageEntry {
	reset := "2026-12-03T14:00:00Z"
	all := []UsageEntry{
		{App: "Antigravity", BucketID: "antigravity.gemini-models", BucketLabel: usageText("Gemini Models"), Slot: "weekly", Kind: "weekly", WindowMinutes: 10080, UsedPercent: 95, ResetsAt: &reset},
		{App: "Claude", BucketID: "claude", Slot: "seven_day", Kind: "weekly", WindowMinutes: 10080, UsedPercent: 85},
		{App: "Codex", BucketID: "codex", Slot: "monthly", Kind: "other", WindowMinutes: 43200, UsedPercent: 88, ResetsAt: &reset},
	}
	return all[:n]
}

// AT-485 A-2 (UL-5): every landing carries the lines, in the summary's order,
// after the instruction lines, whatever the batch shows; a rebuild is the same text.
func TestLandingCarriesUsageLines(t *testing.T) {
	instructions := func() LandingSummary {
		var s LandingSummary
		s.Instructions.Changed = []InstructionChange{{Source: "room", Revision: 3}}
		return s
	}
	for _, n := range []int{0, 1, 3} {
		for _, shape := range []string{"messages", "count only", "instruction and messages"} {
			cfg := landingTestSettings()
			summary := LandingSummary{ThroughSequence: 2, Count: 2}
			if shape == "instruction and messages" {
				summary = instructions()
				summary.ThroughSequence, summary.Count = 2, 2
			}
			if shape == "count only" {
				cfg.MessageCount = 0
			}
			summary.Usage = usageEntries(n)
			newest := []Message{landingTestMessage(2), landingTestMessage(1)}
			plan := PlanLanding(summary, newest, EmptyDeliveryRecord(), cfg, landingTestSize)
			if plan.Err != nil || plan.Batch == nil {
				t.Fatalf("%d %s: %+v", n, shape, plan)
			}
			var want []string
			for _, entry := range summary.Usage {
				line, err := UsageLine(entry)
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, line)
			}
			lines := strings.Split(plan.Prompt.Text, "\n")
			var got []string
			for _, line := range lines {
				if strings.HasPrefix(line, "Usage: ") {
					got = append(got, line)
				}
			}
			if strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("%d %s: usage lines %q, want %q\n%s", n, shape, got, want, plan.Prompt.Text)
			}
			// After the header and the instruction lines, before the empty line.
			header := 1
			if shape == "instruction and messages" {
				header = 2
				if !strings.HasPrefix(lines[1], "Instructions changed (room revision 3)") {
					t.Fatalf("instruction line: %s", plan.Prompt.Text)
				}
			}
			for i, line := range want {
				if lines[header+i] != line {
					t.Fatalf("%d %s: line %d = %q, want %q\n%s", n, shape, header+i, lines[header+i], line, plan.Prompt.Text)
				}
			}
			if lines[header+len(want)] != "" {
				t.Fatalf("%d %s: no empty line after the usage lines\n%s", n, shape, plan.Prompt.Text)
			}
			// The batch record keeps the lines: its rebuild is the planned text, after a restart too.
			stored, err := json.Marshal(plan.Batch)
			if err != nil {
				t.Fatal(err)
			}
			var decoded LandingBatch
			if err := json.Unmarshal(stored, &decoded); err != nil {
				t.Fatal(err)
			}
			rebuilt, err := RebuildLanding(decoded, plan.selectedFor(newest), cfg)
			if err != nil || rebuilt.Text != plan.Prompt.Text {
				t.Fatalf("%d %s: rebuilt text differs (%v)\n%s\n---\n%s", n, shape, err, rebuilt.Text, plan.Prompt.Text)
			}
		}
	}
}

// selectedFor is the shown messages of the plan, from the window it was planned on.
func (p LandingPlan) selectedFor(newest []Message) []Message {
	var shown []Message
	for _, id := range p.Batch.Shown {
		for _, m := range newest {
			if m.ID == id {
				shown = append(shown, m)
			}
		}
	}
	return shown
}

// UL-6: the lines count toward the prompt's size, before any message is shown.
func TestUsageLinesCountTowardTheLandingSize(t *testing.T) {
	summary := LandingSummary{ThroughSequence: 2, Count: 2}
	newest := []Message{landingTestMessage(2), landingTestMessage(1)}
	plain := PlanLanding(summary, newest, EmptyDeliveryRecord(), landingTestSettings(), landingTestSize)
	if plain.Err != nil || len(plain.Batch.Shown) != 2 {
		t.Fatalf("plain: %+v", plain)
	}
	// A route capacity that fits both messages with the usage lines, to the
	// byte, and one byte less: the second message is then left out.
	summary.Usage = usageEntries(3)
	full := PlanLanding(summary, newest, EmptyDeliveryRecord(), landingTestSettings(), landingTestSize)
	if full.Err != nil || len(full.Batch.Shown) != 2 {
		t.Fatalf("full: %+v", full)
	}
	cfg := landingTestSettings()
	cfg.RouteCapacity = int64(landingTestSize(full.Prompt))
	exact := PlanLanding(summary, newest, EmptyDeliveryRecord(), cfg, landingTestSize)
	if exact.Err != nil || len(exact.Batch.Shown) != 2 {
		t.Fatalf("exact budget: %+v", exact)
	}
	cfg.RouteCapacity--
	with := PlanLanding(summary, newest, EmptyDeliveryRecord(), cfg, landingTestSize)
	if with.Err != nil || with.Batch == nil || len(with.Batch.Shown) != 1 {
		t.Fatalf("one byte short: %+v", with)
	}
	if size := landingTestSize(with.Prompt); int64(size) > cfg.RouteCapacity {
		t.Fatalf("prompt is %d bytes, capacity %d", size, cfg.RouteCapacity)
	}
	if !strings.Contains(with.Prompt.Text, "Usage: Claude weekly limit 85% used.") {
		t.Fatal(with.Prompt.Text)
	}
}

// More windows than a worker report can hold is a mismatch with the room: refused visibly.
func TestUsageListBoundIsEnforced(t *testing.T) {
	summary := LandingSummary{ThroughSequence: 1, Count: 1}
	for i := 0; i < 9; i++ {
		summary.Usage = append(summary.Usage, UsageEntry{App: "Claude", BucketID: "claude", Slot: "s", Kind: "weekly", WindowMinutes: 10080, UsedPercent: 90})
	}
	plan := PlanLanding(summary, []Message{landingTestMessage(1)}, EmptyDeliveryRecord(), landingTestSettings(), landingTestSize)
	if plan.Err == nil {
		t.Fatal("nine usage windows planned")
	}
}

// The stored batch validates its usage lines.
func TestDeliveryRecordValidatesUsageLines(t *testing.T) {
	record := EmptyDeliveryRecord()
	record.Batch = &LandingBatch{ID: deliveryTestID("bat", 1), Attempt: 1, Through: 1, Shown: []string{}, K: 1, Usage: []string{"Usage: Claude weekly limit 85% used."}}
	body, err := EncodeDeliveryRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	checkDeliverySchema(t, body)
	// The bound counts characters, as the schema does: 505 multibyte characters
	// are far over 512 bytes and still fit.
	record.Batch.Usage = []string{"Usage: " + strings.Repeat("界", 505)}
	if body, err = EncodeDeliveryRecord(record); err != nil {
		t.Fatalf("a line within the character bound: %v", err)
	}
	checkDeliverySchema(t, body)
	for name, lines := range map[string][]string{
		"not a usage line":         {"Hello"},
		"embedded newline":         {"Usage: a\nb"},
		"over the character bound": {"Usage: " + strings.Repeat("界", 506)},
		"too many":                 {"Usage: 1", "Usage: 2", "Usage: 3", "Usage: 4", "Usage: 5", "Usage: 6", "Usage: 7", "Usage: 8", "Usage: 9"},
	} {
		record.Batch.Usage = lines
		if _, err := EncodeDeliveryRecord(record); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

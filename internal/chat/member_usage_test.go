package chat

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

func usageSummary(t *testing.T, room *roomFixture, member string) []UsageEntry {
	t.Helper()
	summary, err := room.repo.SummarizeMemberMessages(room.ctx, member, 0)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Usage == nil {
		t.Fatalf("usage is nil: the summary must always carry a list")
	}
	return summary.Usage
}

// AT-485 A-1 (UL-1 to UL-4): which windows a member's summary lists, from which
// reading, in which order, against the live setting.
func TestMemberSummaryUsageWindows(t *testing.T) {
	room := newRoomFixture(t)
	managed := mustAttachAgent(t, room, "usage-managed")
	ownerRun := mustAttachAgent(t, room, "usage-owner-run")
	stale := mustAttachAgent(t, room, "usage-stale")
	bare := mustAttachAgent(t, room, "usage-bare")
	for _, id := range []string{managed.Member.ID, stale.Member.ID} {
		if _, err := room.store.DB().Exec(`UPDATE agent_members SET control_mode='managed' WHERE member_id=?`, id); err != nil {
			t.Fatal(err)
		}
	}
	host, hostActor := installWorkerHost(t, room)
	host.Adapters = map[string]string{"claude-stream-json": "x"}
	now := room.clock.Now()
	label := func(s string) *string { return &s }
	resets := now.Add(2 * time.Hour)
	past := now.Add(-time.Minute)
	window := func(bucket string, bucketLabel *string, slot, kind string, minutes int, percent float64, resetsAt *time.Time, age time.Duration) RuntimeLimitWindow {
		return RuntimeLimitWindow{BucketID: bucket, BucketLabel: bucketLabel, Slot: slot, Kind: kind, WindowMinutes: minutes,
			UsedPercent: percent, ResetsAt: resetsAt, ObservedAt: now.Add(-age), Source: "test"}
	}
	put := func(member string, limits []RuntimeLimitWindow) {
		t.Helper()
		idle := "idle"
		if err := room.repo.PutWorkerReport(room.ctx, hostActor, host, member, WorkerReport{Adapter: "claude-stream-json", State: "running", SubState: &idle,
			Limits: limits}); err != nil {
			t.Fatal(err)
		}
	}
	put(managed.Member.ID, []RuntimeLimitWindow{
		window("claude", nil, "seven_day", "weekly", 10080, 85, &resets, time.Minute),
		window("claude", nil, "five_hour", "five_hour", 300, 79, &resets, time.Minute),
		window("claude", nil, "rounding", "weekly", 10080, 79.6, nil, time.Minute),
		window("claude", nil, "expired", "weekly", 10080, 99, &past, time.Minute),
		window("antigravity.gemini-models", label("Gemini Models"), "weekly", "weekly", 10080, 95, &resets, time.Minute),
		window("antigravity.claude-and-gpt-models", label("Claude and GPT models"), "weekly", "weekly", 10080, 90, nil, time.Minute),
		window("codex", nil, "monthly", "other", 43200, 88, &resets, time.Minute),
	})
	put(stale.Member.ID, []RuntimeLimitWindow{
		window("opencode-go", label("OpenCode Go"), "weekly", "weekly", 10080, 99, &resets, 16*time.Minute),
		window("claude", nil, "late", "weekly", 10080, 97, &resets, 16*time.Minute),
	})
	// An owner-run member's readings come from its own runtime: a fresher
	// reading of a group the managed worker also holds, and an old one of a
	// group whose fresh reading is the managed worker's.
	request := validAgentStatus(now)
	request.Runtime = runtimeJSON(t, map[string]any{"limits": []any{
		map[string]any{"bucket_id": "claude", "bucket_label": nil, "slot": "seven_day", "kind": "weekly", "window_minutes": 10080, "used_percent": 90, "resets_at": resets, "observed_at": now, "source": "test"},
		map[string]any{"bucket_id": "codex", "bucket_label": nil, "slot": "monthly", "kind": "other", "window_minutes": 43200, "used_percent": 99, "resets_at": resets, "observed_at": now.Add(-16 * time.Minute), "source": "test"},
		// Current session, but 16 minutes old: no entry.
		map[string]any{"bucket_id": "claude", "bucket_label": nil, "slot": "old-run", "kind": "weekly", "window_minutes": 10080, "used_percent": 97, "resets_at": resets, "observed_at": now.Add(-16 * time.Minute), "source": "test"},
	}})
	if _, err := room.repo.PublishAgentStatus(room.ctx, ownerRun.Issued.Handle, request); err != nil {
		t.Fatal(err)
	}
	resetsUTC := resets.UTC()
	entry := func(app, bucket string, bucketLabel *string, slot, kind string, minutes, percent int, at *time.Time) UsageEntry {
		return UsageEntry{App: app, BucketID: bucket, BucketLabel: bucketLabel, Slot: slot, Kind: kind, WindowMinutes: minutes, UsedPercent: percent, ResetsAt: at}
	}
	claudeAndGPT, gemini := label("Claude and GPT models"), label("Gemini Models")
	wantAt80 := []UsageEntry{
		entry("Antigravity", "antigravity.claude-and-gpt-models", claudeAndGPT, "weekly", "weekly", 10080, 90, nil),
		entry("Antigravity", "antigravity.gemini-models", gemini, "weekly", "weekly", 10080, 95, &resetsUTC),
		entry("Claude", "claude", nil, "rounding", "weekly", 10080, 80, nil),
		entry("Claude", "claude", nil, "seven_day", "weekly", 10080, 90, &resetsUTC),
		entry("Codex", "codex", nil, "monthly", "other", 43200, 88, &resetsUTC),
	}
	// An owner-run member's groups are the ones it holds itself: claude seven_day
	// (its own, fresher reading) and codex monthly (its own old reading; the
	// fresh one is the managed worker's). Not claude "rounding".
	wantOwnerRunAt80 := []UsageEntry{
		entry("Claude", "claude", nil, "seven_day", "weekly", 10080, 90, &resetsUTC),
		entry("Codex", "codex", nil, "monthly", "other", 43200, 88, &resetsUTC),
	}
	same := func(name string, got, want []UsageEntry) {
		t.Helper()
		for i := range got {
			if got[i].ResetsAt != nil {
				at := got[i].ResetsAt.UTC()
				got[i].ResetsAt = &at
			}
		}
		if !reflect.DeepEqual(got, want) {
			g, _ := json.MarshalIndent(got, "", " ")
			w, _ := json.MarshalIndent(want, "", " ")
			t.Fatalf("%s:\n got %s\nwant %s", name, g, w)
		}
	}
	same("managed worker at 80", usageSummary(t, room, managed.Member.ID), wantAt80)
	same("owner-run member at 80 (its own groups only)", usageSummary(t, room, ownerRun.Member.ID), wantOwnerRunAt80)
	// A member whose only group is "late" holds no fresh reading of it, and the
	// other claude groups are not its own.
	same("a member holding only a stale reading", usageSummary(t, room, stale.Member.ID), []UsageEntry{})
	same("a member with no readings", usageSummary(t, room, bare.Member.ID), []UsageEntry{})
	// The setting is read live at each summary.
	room.repo.SettingsHolder().UpdateForTest(func(s *settings.Settings) { s.UsageWarnPercent = 90 })
	same("managed worker at 90", usageSummary(t, room, managed.Member.ID), []UsageEntry{wantAt80[0], wantAt80[1], wantAt80[3]})
	room.repo.SettingsHolder().UpdateForTest(func(s *settings.Settings) { s.UsageWarnPercent = 80 })
	// AT-500 A-6, B-5: with the warning off the summary carries no usage, read live.
	room.repo.SettingsHolder().UpdateForTest(func(s *settings.Settings) { s.UsageWarning = false })
	same("managed worker at 80, warning off", usageSummary(t, room, managed.Member.ID), []UsageEntry{})
	room.repo.SettingsHolder().UpdateForTest(func(s *settings.Settings) { s.UsageWarning = true })
	same("managed worker at 80, warning back on", usageSummary(t, room, managed.Member.ID), wantAt80)
	// A reading ages out: 16 minutes later every reading is old.
	room.clock.Advance(16 * time.Minute)
	same("every reading old", usageSummary(t, room, managed.Member.ID), []UsageEntry{})
	_ = context.Background
}

// The summary's usage list costs the same statements however many windows there are.
func TestMemberSummaryUsageIsAlwaysPresent(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "usage-json")
	summary, err := room.repo.SummarizeMemberMessages(room.ctx, agent.Member.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(summary)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	if string(fields["usage"]) != "[]" {
		t.Fatalf("usage = %s, want []", fields["usage"])
	}
}

// UL-8: the app is the group's display name as the page's usage summary shows it.
func TestUsageAppIsTheDisplayNameThePageShows(t *testing.T) {
	label := func(s string) *string { return &s }
	for _, c := range []struct {
		window RuntimeLimitWindow
		want   string
	}{
		{RuntimeLimitWindow{BucketID: "claude"}, "Claude"},
		{RuntimeLimitWindow{BucketID: "codex"}, "Codex"},
		{RuntimeLimitWindow{BucketID: "opencode-go", BucketLabel: label("OpenCode Go")}, "OpenCode Go"},
		{RuntimeLimitWindow{BucketID: "copilot"}, "Copilot"},
		{RuntimeLimitWindow{BucketID: "antigravity.gemini-models", BucketLabel: label("Gemini Models")}, "Antigravity"},
		{RuntimeLimitWindow{BucketID: "other-app"}, "other-app"},
		{RuntimeLimitWindow{BucketID: "other-app", BucketLabel: label("Other App")}, "Other App"},
	} {
		if got := usageApp(c.window); got != c.want {
			t.Fatalf("%+v: %q, want %q", c.window, got, c.want)
		}
	}
}

// The room orders the app as the page does: case first ignored.
func TestUsageEntriesOrderAppIgnoringCase(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "usage-case")
	if _, err := room.store.DB().Exec(`UPDATE agent_members SET control_mode='managed' WHERE member_id=?`, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	host, hostActor := installWorkerHost(t, room)
	host.Adapters = map[string]string{"claude-stream-json": "x"}
	now := room.clock.Now()
	idle := "idle"
	window := func(bucket string) RuntimeLimitWindow {
		return RuntimeLimitWindow{BucketID: bucket, Slot: "weekly", Kind: "weekly", WindowMinutes: 10080, UsedPercent: 90, ObservedAt: now, Source: "test"}
	}
	if err := room.repo.PutWorkerReport(room.ctx, hostActor, host, agent.Member.ID, WorkerReport{Adapter: "claude-stream-json", State: "running", SubState: &idle,
		Limits: []RuntimeLimitWindow{window("claude"), window("amp"), window("Zed")}}); err != nil {
		t.Fatal(err)
	}
	var apps []string
	for _, entry := range usageSummary(t, room, agent.Member.ID) {
		apps = append(apps, entry.App)
	}
	if !reflect.DeepEqual(apps, []string{"amp", "Claude", "Zed"}) {
		t.Fatalf("order = %v", apps)
	}
}

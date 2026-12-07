package connectorchat

import (
	"math"
	"strings"
	"testing"
	"time"
)

var runtimeAt = time.Date(2026, 10, 11, 23, 0, 0, 0, time.UTC)

func weeklyWindow(slot string, percent float64, at time.Time) RuntimeLimitWindow {
	return RuntimeLimitWindow{BucketID: "codex", Slot: slot, Kind: "weekly", WindowMinutes: 10080, UsedPercent: percent, ObservedAt: at, Source: "codex.rollout.token_count"}
}

func TestRuntimePatchValidation(t *testing.T) {
	effort := "high"
	valid := RuntimePatch{
		Model:  &RuntimeModel{ID: "gpt-x", Effort: &effort, ObservedAt: runtimeAt, Source: "codex.rollout.turn_context"},
		Limits: []RuntimeLimitWindow{weeklyWindow("primary", 87, runtimeAt)},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid patch refused: %v", err)
	}
	for name, patch := range map[string]RuntimePatch{
		"kind not from length": {Limits: []RuntimeLimitWindow{{BucketID: "codex", Slot: "primary", Kind: "five_hour", WindowMinutes: 10080, ObservedAt: runtimeAt, Source: "s"}}},
		"duplicate window":     {Limits: []RuntimeLimitWindow{weeklyWindow("primary", 1, runtimeAt), weeklyWindow("primary", 2, runtimeAt)}},
		"percent over 100":     {Limits: []RuntimeLimitWindow{weeklyWindow("primary", 101, runtimeAt)}},
		"zero observation":     {Model: &RuntimeModel{ID: "gpt-x", Source: "s"}},
		"bad source":           {Model: &RuntimeModel{ID: "gpt-x", ObservedAt: runtimeAt, Source: "Bad Source"}},
		"negative tokens":      {Context: &RuntimeContext{UsedTokens: -1, ObservedAt: runtimeAt, Source: "s"}},
		"empty branch":         {Branch: &RuntimeBranch{ObservedAt: runtimeAt, Source: "s"}},
	} {
		if patch.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Each item and each limit window is ordered on its own: only a strictly
// later observation replaces it, and an omitted item is unchanged.
func TestRuntimeMergeIsPerItem(t *testing.T) {
	cache := RuntimePatch{}
	cache, changed := cache.Merge(RuntimePatch{
		Branch: &RuntimeBranch{Name: "main", ObservedAt: runtimeAt, Source: "codex.rollout.session_meta"},
		Limits: []RuntimeLimitWindow{weeklyWindow("primary", 80, runtimeAt)},
	})
	if !changed || cache.Branch == nil || len(cache.Limits) != 1 {
		t.Fatalf("first merge = %+v %v", cache, changed)
	}
	later := runtimeAt.Add(time.Minute)
	cache, changed = cache.Merge(RuntimePatch{
		Cwd:    &RuntimeCwd{Path: "/work", ObservedAt: later, Source: "codex.rollout.turn_context"},
		Limits: []RuntimeLimitWindow{weeklyWindow("secondary", 10, later)},
	})
	if !changed || !cache.Branch.ObservedAt.Equal(runtimeAt) || len(cache.Limits) != 2 || !cache.Limits[0].ObservedAt.Equal(runtimeAt) {
		t.Fatalf("a sparse update re-dated or dropped other items: %+v", cache)
	}
	if _, changed := cache.Merge(RuntimePatch{Limits: []RuntimeLimitWindow{weeklyWindow("primary", 99, runtimeAt)}}); changed {
		t.Fatal("an equal-time window replaced the cached one")
	}
	updated, changed := cache.Merge(RuntimePatch{Limits: []RuntimeLimitWindow{weeklyWindow("primary", 90, later)}})
	if !changed || updated.Limits[0].UsedPercent != 90 || cache.Limits[0].UsedPercent != 80 {
		t.Fatalf("merge did not replace the later window or changed its receiver: %+v / %+v", updated.Limits, cache.Limits)
	}
}

func TestRuntimeCloneIsDeep(t *testing.T) {
	effort := "high"
	patch := RuntimePatch{Model: &RuntimeModel{ID: "gpt-x", Effort: &effort, ObservedAt: runtimeAt, Source: "s"}, Limits: []RuntimeLimitWindow{weeklyWindow("primary", 1, runtimeAt)}}
	clone := patch.Clone()
	effort = "low"
	patch.Model.ID = "changed"
	patch.Limits[0].UsedPercent = 50
	if clone.Model.ID != "gpt-x" || *clone.Model.Effort != "high" || clone.Limits[0].UsedPercent != 1 {
		t.Fatalf("clone shares state: %+v %+v", clone.Model, clone.Limits)
	}
}

func TestRuntimeRefusesNonFiniteNumbers(t *testing.T) {
	for name, patch := range map[string]RuntimePatch{
		"NaN percent": {Limits: []RuntimeLimitWindow{weeklyWindow("primary", math.NaN(), runtimeAt)}},
		"NaN cost":    {SessionCost: &RuntimeSessionCost{USD: math.NaN(), ObservedAt: runtimeAt, Source: "s"}},
		"infinite":    {SessionCost: &RuntimeSessionCost{USD: math.Inf(1), ObservedAt: runtimeAt, Source: "s"}},
	} {
		if patch.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Runtime report details validate their own bounds, merge strictly later each, and
// deep-copy their pointer fields.
func TestRuntimeDetailsValidateAndMergeIndependently(t *testing.T) {
	at := time.Date(2026, 10, 12, 3, 0, 0, 0, time.UTC)
	str := func(value string) *string { return &value }
	truth := true
	valid := RuntimePatch{
		Subagents:  &RuntimeSubagents{Running: 2, ObservedAt: at, Source: "claude.hook"},
		Compaction: &RuntimeCompaction{InProgress: nil, LastFinishedAt: &at, ObservedAt: at, Source: "claude.hook"},
		Title:      &RuntimeTitle{Text: str("Review"), Kind: str("custom"), ObservedAt: at, Source: "claude.transcript"},
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	removed := RuntimePatch{Title: &RuntimeTitle{Text: nil, Kind: nil, ObservedAt: at, Source: "s"}}
	if err := removed.Validate(); err != nil {
		t.Fatalf("a dated removal with unknown origin was refused: %v", err)
	}
	for name, patch := range map[string]RuntimePatch{
		"negative count": {Subagents: &RuntimeSubagents{Running: -1, ObservedAt: at, Source: "s"}},
		"zero finish":    {Compaction: &RuntimeCompaction{LastFinishedAt: &time.Time{}, ObservedAt: at, Source: "s"}},
		"long title":     {Title: &RuntimeTitle{Text: str(strings.Repeat("é", RuntimeTitleMaxRunes+1)), ObservedAt: at, Source: "s"}},
		"empty title":    {Title: &RuntimeTitle{Text: str(""), ObservedAt: at, Source: "s"}},
		"unknown kind":   {Title: &RuntimeTitle{Text: str("x"), Kind: str("goal"), ObservedAt: at, Source: "s"}},
	} {
		if patch.Validate() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if (RuntimePatch{Title: &RuntimeTitle{Text: str(strings.Repeat("é", RuntimeTitleMaxRunes)), ObservedAt: at, Source: "s"}}).Validate() != nil {
		t.Fatal("a title at the rune bound was refused")
	}
	merged, changed := RuntimePatch{}.Merge(valid)
	if !changed || merged.Subagents.Running != 2 || merged.Compaction.InProgress != nil || *merged.Title.Text != "Review" {
		t.Fatalf("merge = %+v", merged)
	}
	older := RuntimePatch{Subagents: &RuntimeSubagents{Running: 5, ObservedAt: at.Add(-time.Second), Source: "s"},
		Compaction: &RuntimeCompaction{InProgress: &truth, ObservedAt: at, Source: "s"}}
	if again, changed := merged.Merge(older); changed || again.Subagents.Running != 2 {
		t.Fatalf("an older or equal item replaced a newer one: %+v", again)
	}
	clone := valid.Clone()
	*clone.Title.Text, *clone.Compaction.LastFinishedAt = "changed", at.Add(time.Hour)
	if *valid.Title.Text != "Review" || !valid.Compaction.LastFinishedAt.Equal(at) {
		t.Fatal("clone shares pointer fields")
	}
	if (RuntimePatch{Title: valid.Title}).Empty() {
		t.Fatal("a title-only patch reads as empty")
	}
}

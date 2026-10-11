package connectorchat

import (
	"math"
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

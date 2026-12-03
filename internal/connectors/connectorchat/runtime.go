package connectorchat

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
	"unicode/utf8"
)

// Runtime items are native observations a connector publishes beside its
// activity: each carries its own observation time and evidence source, and
// is ordered on its own. Field names and limits follow the frozen
// AgentRuntimeObservation schema.

type RuntimeHarness struct {
	ID         string    `json:"id"`
	Version    *string   `json:"version"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

type RuntimeModel struct {
	ID         string    `json:"id"`
	Effort     *string   `json:"effort"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

type RuntimeContext struct {
	UsedTokens   int64     `json:"used_tokens"`
	WindowTokens *int64    `json:"window_tokens"`
	ObservedAt   time.Time `json:"observed_at"`
	Source       string    `json:"source"`
}

// RuntimeLimitWindow is one window of a shared limit bucket, keyed by
// (BucketID, Slot). Kind derives from WindowMinutes, never from the slot.
type RuntimeLimitWindow struct {
	BucketID      string     `json:"bucket_id"`
	BucketLabel   *string    `json:"bucket_label"`
	Slot          string     `json:"slot"`
	Kind          string     `json:"kind"`
	WindowMinutes int64      `json:"window_minutes"`
	UsedPercent   float64    `json:"used_percent"`
	ResetsAt      *time.Time `json:"resets_at"`
	ObservedAt    time.Time  `json:"observed_at"`
	Source        string     `json:"source"`
}

type RuntimePlan struct {
	Name       string    `json:"name"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

type RuntimeCredits struct {
	Balance    *string   `json:"balance"`
	HasCredits *bool     `json:"has_credits"`
	Unlimited  *bool     `json:"unlimited"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

type RuntimeSessionCost struct {
	USD        float64   `json:"usd"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

type RuntimeCwd struct {
	Path       string    `json:"path"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

type RuntimeBranch struct {
	Name       string    `json:"name"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

// RuntimeSubagents is the count of subagents the harness last reported as
// started and not yet stopped.
type RuntimeSubagents struct {
	Running    int64     `json:"running"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

// RuntimeCompaction is the compaction state: InProgress nil means a started
// compaction's outcome was not observed; LastFinishedAt comes only from a
// positive completion.
type RuntimeCompaction struct {
	InProgress     *bool      `json:"in_progress"`
	LastFinishedAt *time.Time `json:"last_finished_at"`
	ObservedAt     time.Time  `json:"observed_at"`
	Source         string     `json:"source"`
}

// RuntimeTitle is the session title; a nil Text records an observed removal
// and a nil Kind an unreported origin.
type RuntimeTitle struct {
	Text       *string   `json:"text"`
	Kind       *string   `json:"kind"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

// RuntimeTitleMaxRunes bounds a title; a longer one is refused, never truncated.
const RuntimeTitleMaxRunes = 256

// RuntimePatch is one producer update. Every field is optional; a nil item or
// an empty Limits slice leaves the cached item unchanged.
type RuntimePatch struct {
	Harness     *RuntimeHarness      `json:"harness,omitempty"`
	Model       *RuntimeModel        `json:"model,omitempty"`
	Context     *RuntimeContext      `json:"context,omitempty"`
	Limits      []RuntimeLimitWindow `json:"limits,omitempty"`
	Plan        *RuntimePlan         `json:"plan,omitempty"`
	Credits     *RuntimeCredits      `json:"credits,omitempty"`
	SessionCost *RuntimeSessionCost  `json:"session_cost,omitempty"`
	Cwd         *RuntimeCwd          `json:"cwd,omitempty"`
	Branch      *RuntimeBranch       `json:"branch,omitempty"`
	Subagents   *RuntimeSubagents    `json:"subagents,omitempty"`
	Compaction  *RuntimeCompaction   `json:"compaction,omitempty"`
	Title       *RuntimeTitle        `json:"title,omitempty"`
}

// LimitKind derives a window's kind from its length.
func LimitKind(windowMinutes int64) string {
	switch windowMinutes {
	case 300:
		return "five_hour"
	case 10080:
		return "weekly"
	}
	return "other"
}

var (
	runtimeSourcePattern  = regexp.MustCompile(`^[a-z0-9._-]+$`)
	runtimeHarnessPattern = regexp.MustCompile(`^[a-z0-9._-]+$`)
	errInvalidRuntime     = errors.New("invalid runtime item")
)

func runtimeText(value string, limit int) bool {
	length := utf8.RuneCountInString(value)
	return utf8.ValidString(value) && length >= 1 && length <= limit
}

func runtimeOptionalText(value *string, limit int) bool {
	return value == nil || runtimeText(*value, limit)
}

// runtimeNumber refuses NaN and infinities, which JSON cannot encode.
func runtimeNumber(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }

func runtimeObservation(at time.Time, source string) bool {
	return !at.IsZero() && runtimeText(source, 128) && runtimeSourcePattern.MatchString(source)
}

// Validate checks the patch against the frozen schema's item rules. The
// observation-time future skew is the server's to enforce.
func (patch RuntimePatch) Validate() error {
	invalid := func(item string) error { return fmt.Errorf("%w: %s", errInvalidRuntime, item) }
	if item := patch.Harness; item != nil && (!runtimeText(item.ID, 64) || !runtimeHarnessPattern.MatchString(item.ID) ||
		!runtimeOptionalText(item.Version, 128) || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("harness")
	}
	if item := patch.Model; item != nil && (!runtimeText(item.ID, 128) || !runtimeOptionalText(item.Effort, 64) ||
		!runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("model")
	}
	if item := patch.Context; item != nil && (item.UsedTokens < 0 || item.WindowTokens != nil && *item.WindowTokens < 0 ||
		!runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("context")
	}
	seen := map[[2]string]bool{}
	for _, item := range patch.Limits {
		key := [2]string{item.BucketID, item.Slot}
		if seen[key] || !runtimeText(item.BucketID, 128) || !runtimeOptionalText(item.BucketLabel, 256) || !runtimeText(item.Slot, 64) ||
			item.WindowMinutes < 1 || item.Kind != LimitKind(item.WindowMinutes) || !runtimeNumber(item.UsedPercent) || item.UsedPercent < 0 || item.UsedPercent > 100 ||
			!runtimeObservation(item.ObservedAt, item.Source) {
			return invalid("limit window")
		}
		seen[key] = true
	}
	if item := patch.Plan; item != nil && (!runtimeText(item.Name, 64) || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("plan")
	}
	if item := patch.Credits; item != nil && (!runtimeOptionalText(item.Balance, 64) || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("credits")
	}
	if item := patch.SessionCost; item != nil && (!runtimeNumber(item.USD) || item.USD < 0 || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("session cost")
	}
	if item := patch.Cwd; item != nil && (!runtimeText(item.Path, 4096) || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("cwd")
	}
	if item := patch.Branch; item != nil && (!runtimeText(item.Name, 256) || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("branch")
	}
	if item := patch.Subagents; item != nil && (item.Running < 0 || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("subagents")
	}
	if item := patch.Compaction; item != nil && (item.LastFinishedAt != nil && item.LastFinishedAt.IsZero() || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("compaction")
	}
	if item := patch.Title; item != nil && (!runtimeOptionalText(item.Text, RuntimeTitleMaxRunes) ||
		item.Kind != nil && *item.Kind != "custom" && *item.Kind != "generated" || !runtimeObservation(item.ObservedAt, item.Source)) {
		return invalid("title")
	}
	return nil
}

// Merge returns the cache with the patch applied: each item replaces the
// cached one only when its observation is strictly later. The receiver is not
// modified. changed reports whether any item was accepted.
func (cache RuntimePatch) Merge(patch RuntimePatch) (merged RuntimePatch, changed bool) {
	merged = cache
	merged.Limits = append([]RuntimeLimitWindow(nil), cache.Limits...)
	if item := patch.Harness; item != nil && (merged.Harness == nil || item.ObservedAt.After(merged.Harness.ObservedAt)) {
		copy := *item
		merged.Harness, changed = &copy, true
	}
	if item := patch.Model; item != nil && (merged.Model == nil || item.ObservedAt.After(merged.Model.ObservedAt)) {
		copy := *item
		merged.Model, changed = &copy, true
	}
	if item := patch.Context; item != nil && (merged.Context == nil || item.ObservedAt.After(merged.Context.ObservedAt)) {
		copy := *item
		merged.Context, changed = &copy, true
	}
	for _, item := range patch.Limits {
		index := -1
		for i, current := range merged.Limits {
			if current.BucketID == item.BucketID && current.Slot == item.Slot {
				index = i
				break
			}
		}
		switch {
		case index == -1:
			merged.Limits, changed = append(merged.Limits, item), true
		case item.ObservedAt.After(merged.Limits[index].ObservedAt):
			merged.Limits[index], changed = item, true
		}
	}
	if item := patch.Plan; item != nil && (merged.Plan == nil || item.ObservedAt.After(merged.Plan.ObservedAt)) {
		copy := *item
		merged.Plan, changed = &copy, true
	}
	if item := patch.Credits; item != nil && (merged.Credits == nil || item.ObservedAt.After(merged.Credits.ObservedAt)) {
		copy := *item
		merged.Credits, changed = &copy, true
	}
	if item := patch.SessionCost; item != nil && (merged.SessionCost == nil || item.ObservedAt.After(merged.SessionCost.ObservedAt)) {
		copy := *item
		merged.SessionCost, changed = &copy, true
	}
	if item := patch.Cwd; item != nil && (merged.Cwd == nil || item.ObservedAt.After(merged.Cwd.ObservedAt)) {
		copy := *item
		merged.Cwd, changed = &copy, true
	}
	if item := patch.Branch; item != nil && (merged.Branch == nil || item.ObservedAt.After(merged.Branch.ObservedAt)) {
		copy := *item
		merged.Branch, changed = &copy, true
	}
	if item := patch.Subagents; item != nil && (merged.Subagents == nil || item.ObservedAt.After(merged.Subagents.ObservedAt)) {
		copy := *item
		merged.Subagents, changed = &copy, true
	}
	if item := patch.Compaction; item != nil && (merged.Compaction == nil || item.ObservedAt.After(merged.Compaction.ObservedAt)) {
		copy := *item
		merged.Compaction, changed = &copy, true
	}
	if item := patch.Title; item != nil && (merged.Title == nil || item.ObservedAt.After(merged.Title.ObservedAt)) {
		copy := *item
		merged.Title, changed = &copy, true
	}
	return merged, changed
}

// Empty reports whether the patch carries no item.
func (patch RuntimePatch) Empty() bool {
	return patch.Harness == nil && patch.Model == nil && patch.Context == nil && len(patch.Limits) == 0 &&
		patch.Plan == nil && patch.Credits == nil && patch.SessionCost == nil && patch.Cwd == nil && patch.Branch == nil &&
		patch.Subagents == nil && patch.Compaction == nil && patch.Title == nil
}

// Clone returns a deep copy, so a caller's later mutation cannot change it.
func (patch RuntimePatch) Clone() RuntimePatch {
	text := func(value *string) *string {
		if value == nil {
			return nil
		}
		copy := *value
		return &copy
	}
	flag := func(value *bool) *bool {
		if value == nil {
			return nil
		}
		copy := *value
		return &copy
	}
	clone := RuntimePatch{}
	if item := patch.Harness; item != nil {
		copy := *item
		copy.Version = text(item.Version)
		clone.Harness = &copy
	}
	if item := patch.Model; item != nil {
		copy := *item
		copy.Effort = text(item.Effort)
		clone.Model = &copy
	}
	if item := patch.Context; item != nil {
		copy := *item
		if item.WindowTokens != nil {
			window := *item.WindowTokens
			copy.WindowTokens = &window
		}
		clone.Context = &copy
	}
	for _, item := range patch.Limits {
		copy := item
		copy.BucketLabel = text(item.BucketLabel)
		if item.ResetsAt != nil {
			resets := *item.ResetsAt
			copy.ResetsAt = &resets
		}
		clone.Limits = append(clone.Limits, copy)
	}
	if item := patch.Plan; item != nil {
		copy := *item
		clone.Plan = &copy
	}
	if item := patch.Credits; item != nil {
		copy := *item
		copy.Balance, copy.HasCredits, copy.Unlimited = text(item.Balance), flag(item.HasCredits), flag(item.Unlimited)
		clone.Credits = &copy
	}
	if item := patch.SessionCost; item != nil {
		copy := *item
		clone.SessionCost = &copy
	}
	if item := patch.Cwd; item != nil {
		copy := *item
		clone.Cwd = &copy
	}
	if item := patch.Branch; item != nil {
		copy := *item
		clone.Branch = &copy
	}
	if item := patch.Subagents; item != nil {
		copy := *item
		clone.Subagents = &copy
	}
	if item := patch.Compaction; item != nil {
		copy := *item
		copy.InProgress = flag(item.InProgress)
		if item.LastFinishedAt != nil {
			finished := *item.LastFinishedAt
			copy.LastFinishedAt = &finished
		}
		clone.Compaction = &copy
	}
	if item := patch.Title; item != nil {
		copy := *item
		copy.Text, copy.Kind = text(item.Text), text(item.Kind)
		clone.Title = &copy
	}
	return clone
}

// MemberRuntime is the projection of a member's retained runtime items; each
// item adds historical, true when the member is offline or the item came from
// an earlier session. It is read from the room and never published.
type MemberRuntime struct {
	Harness     *RuntimeHarnessView      `json:"harness"`
	Model       *RuntimeModelView        `json:"model"`
	Context     *RuntimeContextView      `json:"context"`
	Limits      []RuntimeLimitWindowView `json:"limits"`
	Plan        *RuntimePlanView         `json:"plan"`
	Credits     *RuntimeCreditsView      `json:"credits"`
	SessionCost *RuntimeSessionCostView  `json:"session_cost"`
	Cwd         *RuntimeCwdView          `json:"cwd"`
	Branch      *RuntimeBranchView       `json:"branch"`
	Subagents   *RuntimeSubagentsView    `json:"subagents"`
	Compaction  *RuntimeCompactionView   `json:"compaction"`
	Title       *RuntimeTitleView        `json:"title"`
}

type RuntimeHarnessView struct {
	RuntimeHarness
	Historical bool `json:"historical"`
}
type RuntimeModelView struct {
	RuntimeModel
	Historical bool `json:"historical"`
}
type RuntimeContextView struct {
	RuntimeContext
	Historical bool `json:"historical"`
}
type RuntimeLimitWindowView struct {
	RuntimeLimitWindow
	Historical bool `json:"historical"`
}
type RuntimePlanView struct {
	RuntimePlan
	Historical bool `json:"historical"`
}
type RuntimeCreditsView struct {
	RuntimeCredits
	Historical bool `json:"historical"`
}
type RuntimeSessionCostView struct {
	RuntimeSessionCost
	Historical bool `json:"historical"`
}
type RuntimeCwdView struct {
	RuntimeCwd
	Historical bool `json:"historical"`
}
type RuntimeBranchView struct {
	RuntimeBranch
	Historical bool `json:"historical"`
}
type RuntimeSubagentsView struct {
	RuntimeSubagents
	Historical bool `json:"historical"`
}
type RuntimeCompactionView struct {
	RuntimeCompaction
	Historical bool `json:"historical"`
}
type RuntimeTitleView struct {
	RuntimeTitle
	Historical bool `json:"historical"`
}

// LatestExhaustedReset selects the last reset time among fully used windows.
func LatestExhaustedReset(windows []RuntimeLimitWindow) *time.Time {
	var latest *time.Time
	for _, window := range windows {
		if window.UsedPercent == 100 && window.ResetsAt != nil && (latest == nil || window.ResetsAt.After(*latest)) {
			reset := window.ResetsAt.UTC()
			latest = &reset
		}
	}
	return latest
}

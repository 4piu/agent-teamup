package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// usageFreshWindow is how recent a reading must be to count: the bound the
// room uses for `historical` (worker_reports.go).
const usageFreshWindow = 15 * time.Minute

// UsageEntry is one usage window of a member's app that is at or above the
// room's warning percent (room.md §13, the member summary's `usage`).
type UsageEntry struct {
	App           string     `json:"app"`
	BucketID      string     `json:"bucket_id"`
	BucketLabel   *string    `json:"bucket_label"`
	Slot          string     `json:"slot"`
	Kind          string     `json:"kind"`
	WindowMinutes int        `json:"window_minutes"`
	UsedPercent   int        `json:"used_percent"`
	ResetsAt      *time.Time `json:"resets_at"`
}

// usageApp is the window group's display name as the page's usage summary
// shows it: Antigravity for a model-group bucket, else the bucket's label,
// else its app's name, else its id.
func usageApp(window RuntimeLimitWindow) string {
	if strings.HasPrefix(window.BucketID, "antigravity.") && len(window.BucketID) > len("antigravity.") {
		return "Antigravity"
	}
	if window.BucketLabel != nil && *window.BucketLabel != "" {
		return *window.BucketLabel
	}
	switch window.BucketID {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "opencode":
		return "OpenCode"
	case "copilot":
		return "Copilot"
	}
	return window.BucketID
}

// usageModelGroup is the part of an Antigravity bucket's label that names its
// model group, shortened as the page does (page.md UW-6); empty for any other app.
func usageModelGroup(window RuntimeLimitWindow) string {
	const prefix = "antigravity."
	if !strings.HasPrefix(window.BucketID, prefix) || len(window.BucketID) == len(prefix) {
		return ""
	}
	if window.BucketLabel != nil {
		label := usageModelsSuffix.ReplaceAllString(strings.TrimSpace(*window.BucketLabel), "")
		if label = strings.TrimSpace(strings.ReplaceAll(label, " and ", "/")); label != "" {
			return label
		}
	}
	return window.BucketID[len(prefix):]
}

var usageModelsSuffix = regexp.MustCompile(`(?i)(?:^|\s+)models$`)

var usageKindOrder = map[string]int{"five_hour": 0, "weekly": 1, "other": 2}

// memberUsage returns the member's usage windows at or above the room's
// warning percent (UL-1 to UL-4): the window groups the member itself has a
// stored reading of, read from every member of the room that shares them.
func (r *Repository) memberUsage(ctx context.Context, memberID string) ([]UsageEntry, error) {
	members, err := r.ListMembers(ctx)
	if err != nil {
		return nil, fmt.Errorf("read usage windows: %w", err)
	}
	if !r.settings.Get().UsageWarning {
		// B-5: while the warning is off, deliveries carry no usage.
		return []UsageEntry{}, nil
	}
	now := r.now()
	warn := r.settings.Get().UsageWarnPercent
	mine := map[[2]string]bool{}
	groups := map[[2]string][]RuntimeLimitWindow{}
	for _, member := range members {
		if member.Kind != MemberAgent {
			continue
		}
		var windows []RuntimeLimitWindow
		if member.ControlMode == "managed" {
			if member.Worker != nil {
				windows = member.Worker.Limits
			}
		} else if len(member.Runtime) > 0 {
			var runtime struct {
				Limits []RuntimeLimitWindow `json:"limits"`
			}
			if err := json.Unmarshal(member.Runtime, &runtime); err != nil {
				return nil, fmt.Errorf("%w: stored runtime limits: %v", ErrInvariant, err)
			}
			windows = runtime.Limits
		}
		for _, window := range windows {
			key := [2]string{window.BucketID, window.Slot}
			if member.ID == memberID {
				mine[key] = true
			}
			groups[key] = append(groups[key], window)
		}
	}
	type shown struct {
		window RuntimeLimitWindow
		group  string
		entry  UsageEntry
	}
	var result []shown
	for key, readings := range groups {
		if !mine[key] {
			continue
		}
		var best *RuntimeLimitWindow
		for i := range readings {
			reading := &readings[i]
			if reading.Historical || now.Sub(reading.ObservedAt) > usageFreshWindow ||
				(reading.ResetsAt != nil && !reading.ResetsAt.After(now)) {
				continue
			}
			if best == nil || reading.ObservedAt.After(best.ObservedAt) {
				best = reading
			}
		}
		if best == nil {
			continue
		}
		percent := int(math.Round(best.UsedPercent))
		if int64(percent) < warn {
			continue
		}
		var resets *time.Time
		if best.ResetsAt != nil {
			value := best.ResetsAt.UTC()
			resets = &value
		}
		result = append(result, shown{window: *best, group: usageModelGroup(*best), entry: UsageEntry{
			App: usageApp(*best), BucketID: best.BucketID, BucketLabel: best.BucketLabel, Slot: best.Slot, Kind: best.Kind,
			WindowMinutes: best.WindowMinutes, UsedPercent: percent, ResetsAt: resets}})
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		// The page orders the app with localeCompare, which ignores case first.
		if la, lb := strings.ToLower(a.entry.App), strings.ToLower(b.entry.App); la != lb {
			return la < lb
		}
		if a.entry.App != b.entry.App {
			return a.entry.App < b.entry.App
		}
		if usageKindOrder[a.entry.Kind] != usageKindOrder[b.entry.Kind] {
			return usageKindOrder[a.entry.Kind] < usageKindOrder[b.entry.Kind]
		}
		if a.group != b.group {
			return a.group < b.group
		}
		if a.entry.WindowMinutes != b.entry.WindowMinutes {
			return a.entry.WindowMinutes < b.entry.WindowMinutes
		}
		if a.entry.BucketID != b.entry.BucketID {
			return a.entry.BucketID < b.entry.BucketID
		}
		return a.entry.Slot < b.entry.Slot
	})
	entries := make([]UsageEntry, 0, len(result))
	for _, item := range result {
		entries = append(entries, item.entry)
	}
	return entries, nil
}

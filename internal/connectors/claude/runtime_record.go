package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// The runtime record is a Claude session's last runtime observations (model,
// context, limit windows and the rest), written by the status-line wrapper
// and the SessionStart command hook. Like the lifecycle record, it is written
// while no connector is attached, and the connector publishes it for display.
// It never affects routing.

const (
	statusLineSource   = "claude.statusline"
	sessionStartSource = "claude.hook.session_start"
	claudeLimitBucket  = "claude"
)

func runtimeRecordPath(projectRoot, sessionID string) string {
	return filepath.Join(eventRecordDirectory(projectRoot), sessionID+".runtime.json")
}

// writeRuntimeRecord merges the patch into the session's record: each item
// replaces the recorded one only when strictly later. It shares the session's
// lock with the lifecycle record. An existing record that cannot be read is
// kept, and a merged record over the publication budget is not written.
// Unless wait is set, a held lock skips this observation instead of waiting:
// the status line must never be delayed, and its next run carries newer values.
func writeRuntimeRecord(projectRoot, sessionID string, patch connectorchat.RuntimePatch, wait bool) error {
	if patch.Empty() {
		return nil
	}
	return withSessionLock(projectRoot, sessionID, wait, func() error {
		return mergeRuntimeRecordLocked(projectRoot, sessionID, patch)
	})
}

// withSessionLock runs fn holding the session's record lock. Unless wait is
// set, a held lock skips fn and returns nil.
func withSessionLock(projectRoot, sessionID string, wait bool, fn func() error) error {
	directory := eventRecordDirectory(projectRoot)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(directory, sessionID+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(lock.Fd()), how); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil
		}
		return err
	}
	return fn()
}

// mergeRuntimeRecordLocked merges the patch into the record; the caller holds
// the session lock.
func mergeRuntimeRecordLocked(projectRoot, sessionID string, patch connectorchat.RuntimePatch) error {
	if patch.Empty() {
		return nil
	}
	current, _, err := readRuntimeRecord(projectRoot, sessionID)
	if err != nil {
		return err
	}
	merged, changed := current.Merge(patch)
	if !changed {
		return nil
	}
	if err := localroom.CheckRuntimeBudget(merged); err != nil {
		return err
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	return replaceFileAtomically(runtimeRecordPath(projectRoot, sessionID), encoded)
}

// replaceFileAtomically writes data beside path and renames it into place.
func replaceFileAtomically(path string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

// readRuntimeRecord returns the session's runtime record; found is false when
// none was written. A record that does not parse or validate is an error.
func readRuntimeRecord(projectRoot, sessionID string) (connectorchat.RuntimePatch, bool, error) {
	data, err := os.ReadFile(runtimeRecordPath(projectRoot, sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return connectorchat.RuntimePatch{}, false, nil
	}
	if err != nil {
		return connectorchat.RuntimePatch{}, false, err
	}
	var patch connectorchat.RuntimePatch
	if err := json.Unmarshal(data, &patch); err != nil {
		return connectorchat.RuntimePatch{}, false, errors.New("Claude runtime record is invalid")
	}
	if err := patch.Validate(); err != nil {
		return connectorchat.RuntimePatch{}, false, fmt.Errorf("Claude runtime record is invalid: %w", err)
	}
	return patch, true, nil
}

// statusLineInput is the part of Claude's documented status-line input that
// Teamup records (https://code.claude.com/docs/en/statusline).
type statusLineInput struct {
	SessionID string  `json:"session_id"`
	Cwd       string  `json:"cwd"`
	Version   *string `json:"version"`
	Model     *struct {
		ID string `json:"id"`
	} `json:"model"`
	Effort *struct {
		Level *string `json:"level"`
	} `json:"effort"`
	Workspace *struct {
		CurrentDir string `json:"current_dir"`
		ProjectDir string `json:"project_dir"`
	} `json:"workspace"`
	ContextWindow *struct {
		Size         *int64 `json:"context_window_size"`
		CurrentUsage *struct {
			Input         int64 `json:"input_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
		} `json:"current_usage"`
	} `json:"context_window"`
	RateLimits *struct {
		FiveHour *statusLineWindow `json:"five_hour"`
		SevenDay *statusLineWindow `json:"seven_day"`
	} `json:"rate_limits"`
	Cost *struct {
		TotalUSD *float64 `json:"total_cost_usd"`
	} `json:"cost"`
	Worktree *struct {
		Branch *string `json:"branch"`
	} `json:"worktree"`
}

type statusLineWindow struct {
	UsedPercentage *float64 `json:"used_percentage"`
	ResetsAt       *int64   `json:"resets_at"`
}

// statusLineRuntime maps one status-line input to runtime items dated at the
// wrapper's entry. An item the input lacks is omitted, never cleared; an item
// that fails the schema is dropped alone and reported.
func statusLineRuntime(input statusLineInput, at time.Time) (connectorchat.RuntimePatch, error) {
	var patch connectorchat.RuntimePatch
	if input.Version != nil {
		patch.Harness = &connectorchat.RuntimeHarness{ID: "claude", Version: input.Version, ObservedAt: at, Source: statusLineSource}
	}
	if input.Model != nil && input.Model.ID != "" {
		var effort *string
		if input.Effort != nil {
			effort = input.Effort.Level
		}
		patch.Model = &connectorchat.RuntimeModel{ID: input.Model.ID, Effort: effort, ObservedAt: at, Source: statusLineSource}
	}
	// The same input tokens Claude's used_percentage counts. current_usage is
	// null before the first API call and after /compact; the last item stays.
	if window := input.ContextWindow; window != nil && window.CurrentUsage != nil {
		usage := window.CurrentUsage
		patch.Context = &connectorchat.RuntimeContext{
			UsedTokens:   usage.Input + usage.CacheCreation + usage.CacheRead,
			WindowTokens: window.Size, ObservedAt: at, Source: statusLineSource,
		}
	}
	if limits := input.RateLimits; limits != nil {
		for _, slot := range []struct {
			name    string
			minutes int64
			window  *statusLineWindow
		}{{"five_hour", 300, limits.FiveHour}, {"seven_day", 10080, limits.SevenDay}} {
			if slot.window == nil || slot.window.UsedPercentage == nil {
				continue
			}
			var resets *time.Time
			if slot.window.ResetsAt != nil {
				stamp := time.Unix(*slot.window.ResetsAt, 0).UTC()
				resets = &stamp
			}
			patch.Limits = append(patch.Limits, connectorchat.RuntimeLimitWindow{
				BucketID: claudeLimitBucket, Slot: slot.name, Kind: connectorchat.LimitKind(slot.minutes), WindowMinutes: slot.minutes,
				UsedPercent: *slot.window.UsedPercentage, ResetsAt: resets, ObservedAt: at, Source: statusLineSource,
			})
		}
	}
	if input.Cost != nil && input.Cost.TotalUSD != nil {
		patch.SessionCost = &connectorchat.RuntimeSessionCost{USD: *input.Cost.TotalUSD, ObservedAt: at, Source: statusLineSource}
	}
	cwd := input.Cwd
	if input.Workspace != nil && input.Workspace.CurrentDir != "" {
		cwd = input.Workspace.CurrentDir
	}
	if cwd != "" {
		patch.Cwd = &connectorchat.RuntimeCwd{Path: cwd, ObservedAt: at, Source: statusLineSource}
	}
	if input.Worktree != nil && input.Worktree.Branch != nil && *input.Worktree.Branch != "" {
		patch.Branch = &connectorchat.RuntimeBranch{Name: *input.Worktree.Branch, ObservedAt: at, Source: statusLineSource}
	}
	return keepValidItems(patch)
}

// keepValidItems drops each item that fails the schema on its own, so one
// out-of-range value does not discard the rest of the observation.
func keepValidItems(patch connectorchat.RuntimePatch) (connectorchat.RuntimePatch, error) {
	var kept connectorchat.RuntimePatch
	var problems []error
	try := func(single connectorchat.RuntimePatch, keep func()) {
		if err := single.Validate(); err != nil {
			problems = append(problems, err)
			return
		}
		keep()
	}
	if item := patch.Harness; item != nil {
		try(connectorchat.RuntimePatch{Harness: item}, func() { kept.Harness = item })
	}
	if item := patch.Model; item != nil {
		try(connectorchat.RuntimePatch{Model: item}, func() { kept.Model = item })
	}
	if item := patch.Context; item != nil {
		try(connectorchat.RuntimePatch{Context: item}, func() { kept.Context = item })
	}
	for _, item := range patch.Limits {
		item := item
		try(connectorchat.RuntimePatch{Limits: []connectorchat.RuntimeLimitWindow{item}}, func() { kept.Limits = append(kept.Limits, item) })
	}
	if item := patch.SessionCost; item != nil {
		try(connectorchat.RuntimePatch{SessionCost: item}, func() { kept.SessionCost = item })
	}
	if item := patch.Cwd; item != nil {
		try(connectorchat.RuntimePatch{Cwd: item}, func() { kept.Cwd = item })
	}
	if item := patch.Branch; item != nil {
		try(connectorchat.RuntimePatch{Branch: item}, func() { kept.Branch = item })
	}
	return kept, errors.Join(problems...)
}

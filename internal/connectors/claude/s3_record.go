package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// The S3 state derives running subagents, compaction and the title from
// command hooks. It lives in a sidecar beside the
// runtime record, under the same session lock, because each item depends on
// earlier events, not only on the current one.

const (
	subagentSource   = "claude.hook.subagent"
	compactionSource = "claude.hook.compact"
	titleHookSource  = "claude.hook.session_start"
)

type s3State struct {
	// ResetAt is the latest process-start cutoff; events at or before it
	// never change the subagent set.
	ResetAt time.Time             `json:"reset_at"`
	Agents  map[string]agentState `json:"agents"`
	// Progress is the latest compaction progress event; FinishedAt is the
	// latest positive completion, kept apart so neither regresses the other.
	Progress   *progressState `json:"progress"`
	FinishedAt *time.Time     `json:"finished_at"`
	// BoundaryAt is the latest turn boundary: an older PreCompact arriving
	// late never revives a compaction the boundary already passed.
	BoundaryAt time.Time `json:"boundary_at"`
	// SeenTitle is the transcript title seen at the previous scan.
	SeenTitle *transcriptTitle `json:"seen_title"`
	// Pending holds items not yet merged into the runtime record because
	// that write failed; the next hook retries them with their own times.
	Pending *connectorchat.RuntimePatch `json:"pending,omitempty"`
}

type agentState struct {
	Running bool      `json:"running"`
	At      time.Time `json:"at"`
}

type progressState struct {
	InProgress *bool     `json:"in_progress"`
	At         time.Time `json:"at"`
}

// transcriptTitle is a title found in the transcript; Kind is custom or
// generated.
type transcriptTitle struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// s3Event is one hook's contribution. At is the hook-entry time.
type s3Event struct {
	Event           string
	Source          string
	AgentID         string
	At              time.Time
	SessionTitle    string
	TranscriptTitle *transcriptTitle
}

func s3StatePath(projectRoot, sessionID string) string {
	return filepath.Join(eventRecordDirectory(projectRoot), sessionID+".s3.json")
}

// recordS3Event applies one hook to the session's S3 state and records the
// resulting items, both under the session lock. An unreadable state is kept
// and reported, as with the other records.
func recordS3Event(projectRoot, sessionID string, event s3Event) error {
	return withSessionLock(projectRoot, sessionID, true, func() error {
		state, err := readS3State(projectRoot, sessionID)
		if err != nil {
			return err
		}
		before, err := json.Marshal(state)
		if err != nil {
			return err
		}
		patch, problems := applyS3Event(&state, event, time.Now().UTC())
		if state.Pending != nil {
			patch, _ = state.Pending.Merge(patch)
		}
		if patch.Empty() {
			encoded, err := json.Marshal(state)
			if err != nil || bytes.Equal(before, encoded) {
				return errors.Join(problems, err) // most turn hooks change nothing here
			}
			return errors.Join(problems, replaceFileAtomically(s3StatePath(projectRoot, sessionID), encoded))
		}
		// A failed record write keeps the items pending instead of losing a
		// transition the state has already consumed (such as a seen title).
		mergeErr := mergeRuntimeRecordLocked(projectRoot, sessionID, patch)
		state.Pending = nil
		if mergeErr != nil {
			state.Pending = &patch
		}
		encoded, err := json.Marshal(state)
		if err != nil {
			return errors.Join(problems, mergeErr, err)
		}
		return errors.Join(problems, mergeErr, replaceFileAtomically(s3StatePath(projectRoot, sessionID), encoded))
	})
}

func readS3State(projectRoot, sessionID string) (s3State, error) {
	data, err := os.ReadFile(s3StatePath(projectRoot, sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return s3State{}, nil
	}
	if err != nil {
		return s3State{}, err
	}
	var state s3State
	if err := json.Unmarshal(data, &state); err != nil {
		return s3State{}, errors.New("Claude S3 state is invalid")
	}
	return state, nil
}

// applyS3Event updates the state for one hook and returns the items to
// record. computed dates the derived count and compaction items: they are
// computed under the lock, so a delayed event that changes them still
// publishes. Titles carry the hook's own time.
func applyS3Event(state *s3State, event s3Event, computed time.Time) (connectorchat.RuntimePatch, error) {
	var patch connectorchat.RuntimePatch
	var problems []error
	if state.Agents == nil {
		state.Agents = map[string]agentState{}
	}
	subagentsChanged, compactionChanged := false, false
	switch event.Event {
	case "SubagentStart", "SubagentStop":
		if event.AgentID == "" || !event.At.After(state.ResetAt) {
			break
		}
		if current, ok := state.Agents[event.AgentID]; ok && !event.At.After(current.At) {
			break
		}
		state.Agents[event.AgentID] = agentState{Running: event.Event == "SubagentStart", At: event.At}
		subagentsChanged = true
	}
	if event.AgentID != "" {
		pruneStoppedAgents(state)
		// Every other event from inside a subagent describes that subagent.
		return withSubagents(patch, state, subagentsChanged, computed), nil
	}
	switch event.Event {
	case "SessionStart":
		// Only a new process has no running children: resume and clear can be
		// in-process switches.
		if event.Source == "startup" && event.At.After(state.ResetAt) {
			state.ResetAt = event.At
			for id, agent := range state.Agents {
				if !agent.At.After(event.At) && agent.Running {
					state.Agents[id] = agentState{Running: false, At: agent.At}
				}
			}
			subagentsChanged = true
		}
	case "PreCompact", "PostCompact":
		running := event.Event == "PreCompact"
		// A start older than the latest boundary is stale; a finish is a
		// positive fact and applies whenever it is the newest progress event.
		newer := state.Progress == nil || event.At.After(state.Progress.At)
		if newer && (!running || event.At.After(state.BoundaryAt)) {
			state.Progress = &progressState{InProgress: &running, At: event.At}
			compactionChanged = true
		}
		if !running && (state.FinishedAt == nil || event.At.After(*state.FinishedAt)) {
			finished := event.At
			state.FinishedAt = &finished
			compactionChanged = true
		}
	}
	switch event.Event {
	case "Stop", "StopFailure", "UserPromptSubmit", "SessionStart":
		// A turn boundary is not proof that a started compaction finished.
		if state.Progress != nil && state.Progress.InProgress != nil && *state.Progress.InProgress && event.At.After(state.Progress.At) {
			state.Progress = &progressState{At: event.At}
			compactionChanged = true
		}
		if event.At.After(state.BoundaryAt) {
			state.BoundaryAt = event.At
		}
	}
	pruneStoppedAgents(state)
	patch = withSubagents(patch, state, subagentsChanged, computed)
	if compactionChanged {
		item := &connectorchat.RuntimeCompaction{ObservedAt: computed, Source: compactionSource}
		if state.Progress != nil {
			item.InProgress = state.Progress.InProgress
		}
		item.LastFinishedAt = state.FinishedAt
		patch.Compaction = item
	}
	title, err := s3Title(state, event)
	if err != nil {
		problems = append(problems, err)
	}
	patch.Title = title
	return patch, errors.Join(problems...)
}

// stoppedAgentsKept is how many stopped subagents the map remembers, so a late
// event of a stopped subagent still can't revive it; the least recently used
// are dropped first (connector.md §4.3, R-11).
const stoppedAgentsKept = 256

func pruneStoppedAgents(state *s3State) {
	var stopped []string
	for id, agent := range state.Agents {
		if !agent.Running {
			stopped = append(stopped, id)
		}
	}
	if len(stopped) <= stoppedAgentsKept {
		return
	}
	sort.Slice(stopped, func(i, j int) bool { return state.Agents[stopped[i]].At.Before(state.Agents[stopped[j]].At) })
	for _, id := range stopped[:len(stopped)-stoppedAgentsKept] {
		delete(state.Agents, id)
	}
}

func withSubagents(patch connectorchat.RuntimePatch, state *s3State, changed bool, computed time.Time) connectorchat.RuntimePatch {
	if !changed {
		return patch
	}
	var running int64
	for _, agent := range state.Agents {
		if agent.Running {
			running++
		}
	}
	patch.Subagents = &connectorchat.RuntimeSubagents{Running: running, ObservedAt: computed, Source: subagentSource}
	return patch
}

// s3Title applies SessionStart's documented session_title first; only then is
// the transcript's current title stored as seen without applying. Otherwise a
// transcript title applies when it changed since the previous scan, so an
// unchanged old title never re-dates or overrides a newer one.
func s3Title(state *s3State, event s3Event) (*connectorchat.RuntimeTitle, error) {
	var refused error
	if event.Event == "SessionStart" && event.SessionTitle != "" && utf8.RuneCountInString(event.SessionTitle) > connectorchat.RuntimeTitleMaxRunes {
		// The hook title is refused, so the transcript title still applies.
		refused = fmt.Errorf("Claude session title exceeds %d characters; not recorded", connectorchat.RuntimeTitleMaxRunes)
	} else if event.Event == "SessionStart" && event.SessionTitle != "" {
		if event.TranscriptTitle != nil {
			seen := *event.TranscriptTitle
			state.SeenTitle = &seen
		}
		return newTitle(event.SessionTitle, "custom", event.At, titleHookSource), nil
	}
	candidate := event.TranscriptTitle
	if candidate == nil || state.SeenTitle != nil && *state.SeenTitle == *candidate {
		return nil, refused
	}
	seen := *candidate
	state.SeenTitle = &seen
	if utf8.RuneCountInString(candidate.Text) > connectorchat.RuntimeTitleMaxRunes {
		return nil, errors.Join(refused, fmt.Errorf("Claude transcript title exceeds %d characters; not recorded", connectorchat.RuntimeTitleMaxRunes))
	}
	return newTitle(candidate.Text, candidate.Kind, event.At, transcriptSource), refused
}

func newTitle(text, kind string, at time.Time, source string) *connectorchat.RuntimeTitle {
	return &connectorchat.RuntimeTitle{Text: &text, Kind: &kind, ObservedAt: at, Source: source}
}

package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// Decision: coalesce each scan into one temporary, byte-bounded batch before
// publishing into localroom's single retained cache. Serves: independently
// dated evidence without replaying intermediate states to every room reader.
// Evidence: strictly-later Merge preserves the final per-item observations.
// Alternatives: publish every line (serial PUTs), or retain a second cache
// (duplicates retention policy). Cost: one temporary batch using localroom's
// existing byte budget; overflow refuses the whole batch, not lifecycle work.
// The batch is discarded after the poll. No telemetry value affects routing.

func (observer *rolloutObserver) readRuntimeHeader() {
	if observer.publishRuntime == nil {
		return
	}
	if observer.headerInfo != nil && os.SameFile(observer.headerInfo, observer.info) && observer.info.Size() >= observer.headerInfo.Size() {
		return
	}
	file, err := os.Open(observer.path)
	if err != nil {
		return
	}
	defer file.Close()
	observer.headerInfo = observer.info
	// Read at most one native line plus its delimiter. This is separate from
	// the tail and follow offsets, so the metadata cannot disappear at >4 MiB.
	reader := bufio.NewReader(io.LimitReader(file, rolloutMaxLineBytes+1))
	line, err := reader.ReadBytes('\n')
	observer.headerRead += int64(len(line))
	if err != nil || len(line) > rolloutMaxLineBytes+1 {
		return
	}
	var header struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &header) != nil || header.Type != "session_meta" {
		return
	}
	observer.emitRuntime(bytes.TrimSuffix(line, []byte{'\n'}))
}

func (room *localRoom) reportRuntimeError(err error) {
	if room.runtimeWarned {
		return
	}
	room.runtimeWarned = true
	fmt.Fprintln(os.Stderr, "Teamup: Codex runtime observation could not be published:", err)
}

func (observer *rolloutObserver) emitRuntime(line []byte) {
	if observer.publishRuntime == nil {
		return
	}
	patch, err := parseRolloutRuntime(line)
	if err != nil {
		if observer.runtimeError != nil {
			observer.runtimeError(err)
		}
		return
	}
	observer.observeLimitWindows(patch.Limits)
	if patch.Empty() || observer.runtimeOverflow {
		return
	}
	merged, changed := observer.runtimePending.Merge(patch)
	if !changed {
		return
	}
	if err := localroom.CheckRuntimeBudget(merged); err != nil {
		observer.runtimePending = connectorchat.RuntimePatch{}
		observer.runtimeOverflow = true
		if observer.runtimeError != nil {
			observer.runtimeError(err)
		}
		return
	}
	observer.runtimePending = merged
}

func parseRolloutRuntime(line []byte) (connectorchat.RuntimePatch, error) {
	var patch connectorchat.RuntimePatch
	// Skip message bodies before decoding; telemetry has its own parser and
	// errors never feed the lifecycle-confidence state machine.
	if !bytes.Contains(line, []byte(`"session_meta"`)) && !bytes.Contains(line, []byte(`"turn_context"`)) && !bytes.Contains(line, []byte(`"token_count"`)) && !bytes.Contains(line, []byte(`"compacted"`)) {
		return patch, nil
	}
	var record struct {
		Timestamp time.Time       `json:"timestamp"`
		Type      string          `json:"type"`
		Payload   json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(line, &record); err != nil {
		return patch, errors.New("Codex runtime record is not valid JSON")
	}
	if record.Type != "session_meta" && record.Type != "turn_context" && record.Type != "event_msg" && record.Type != "compacted" {
		return patch, nil
	}
	if record.Timestamp.IsZero() {
		return patch, errors.New("Codex runtime record has no observation time")
	}
	at := record.Timestamp.UTC()
	switch record.Type {
	case "compacted":
		// A complete native compacted record proves a finish, not a start.
		// Its replacement history is deliberately neither decoded nor retained.
		// The ordinary bounded line/tail reader controls which records we see.
		payload := bytes.TrimSpace(record.Payload)
		if len(payload) == 0 || payload[0] != '{' {
			return patch, errors.New("Codex runtime compaction payload is not an object")
		}
		finished := false
		patch.Compaction = &connectorchat.RuntimeCompaction{InProgress: &finished, LastFinishedAt: &at, ObservedAt: at, Source: "codex.rollout.compacted"}
	case "session_meta":
		var payload struct {
			CLIVersion *string `json:"cli_version"`
			Cwd        *string `json:"cwd"`
			Git        *struct {
				Branch *string `json:"branch"`
			} `json:"git"`
		}
		if json.Unmarshal(record.Payload, &payload) != nil {
			return patch, errors.New("Codex runtime metadata is invalid")
		}
		patch.Harness = &connectorchat.RuntimeHarness{ID: "codex", Version: payload.CLIVersion, ObservedAt: at, Source: "codex.rollout.session_meta"}
		if payload.Cwd != nil {
			patch.Cwd = &connectorchat.RuntimeCwd{Path: *payload.Cwd, ObservedAt: at, Source: "codex.rollout.session_meta"}
		}
		if payload.Git != nil && payload.Git.Branch != nil {
			patch.Branch = &connectorchat.RuntimeBranch{Name: *payload.Git.Branch, ObservedAt: at, Source: "codex.rollout.session_meta"}
		}
	case "turn_context":
		var payload struct {
			Model  *string `json:"model"`
			Effort *string `json:"effort"`
			Cwd    *string `json:"cwd"`
		}
		if json.Unmarshal(record.Payload, &payload) != nil {
			return patch, errors.New("Codex runtime turn context is invalid")
		}
		if payload.Model != nil {
			patch.Model = &connectorchat.RuntimeModel{ID: *payload.Model, Effort: payload.Effort, ObservedAt: at, Source: "codex.rollout.turn_context"}
		}
		if payload.Cwd != nil {
			patch.Cwd = &connectorchat.RuntimeCwd{Path: *payload.Cwd, ObservedAt: at, Source: "codex.rollout.turn_context"}
		}
	case "event_msg":
		var payload struct {
			Type string `json:"type"`
			Info *struct {
				Last *struct {
					Total *int64 `json:"total_tokens"`
				} `json:"last_token_usage"`
				Window *int64 `json:"model_context_window"`
			} `json:"info"`
			Limits *struct {
				ID        *string              `json:"limit_id"`
				Label     *string              `json:"limit_name"`
				Plan      *string              `json:"plan_type"`
				Primary   *nativeRuntimeWindow `json:"primary"`
				Secondary *nativeRuntimeWindow `json:"secondary"`
				Credits   *struct {
					Balance    *string `json:"balance"`
					HasCredits *bool   `json:"has_credits"`
					Unlimited  *bool   `json:"unlimited"`
				} `json:"credits"`
			} `json:"rate_limits"`
		}
		if json.Unmarshal(record.Payload, &payload) != nil {
			return patch, errors.New("Codex runtime token count is invalid")
		}
		if payload.Type != "token_count" {
			return patch, nil
		}
		const source = "codex.rollout.token_count"
		if payload.Info != nil && payload.Info.Last != nil && payload.Info.Last.Total != nil {
			patch.Context = &connectorchat.RuntimeContext{UsedTokens: *payload.Info.Last.Total, WindowTokens: payload.Info.Window, ObservedAt: at, Source: source}
		}
		if limits := payload.Limits; limits != nil {
			if limits.Plan != nil {
				patch.Plan = &connectorchat.RuntimePlan{Name: *limits.Plan, ObservedAt: at, Source: source}
			}
			if limits.Credits != nil && (limits.Credits.Balance != nil || limits.Credits.HasCredits != nil || limits.Credits.Unlimited != nil) {
				patch.Credits = &connectorchat.RuntimeCredits{Balance: limits.Credits.Balance, HasCredits: limits.Credits.HasCredits, Unlimited: limits.Credits.Unlimited, ObservedAt: at, Source: source}
			}
			for _, slot := range []struct {
				name   string
				window *nativeRuntimeWindow
			}{{"primary", limits.Primary}, {"secondary", limits.Secondary}} {
				if slot.window == nil {
					continue
				}
				if limits.ID == nil || slot.window.Minutes == nil || slot.window.Percent == nil {
					return connectorchat.RuntimePatch{}, errors.New("Codex runtime window lacks its identity, length or use")
				}
				var reset *time.Time
				if slot.window.Reset != nil {
					stamp := time.Unix(*slot.window.Reset, 0).UTC()
					if stamp.Year() < 1 || stamp.Year() > 9999 {
						return connectorchat.RuntimePatch{}, errors.New("Codex runtime reset is outside date-time range")
					}
					reset = &stamp
				}
				patch.Limits = append(patch.Limits, connectorchat.RuntimeLimitWindow{BucketID: *limits.ID, BucketLabel: limits.Label, Slot: slot.name, Kind: connectorchat.LimitKind(*slot.window.Minutes), WindowMinutes: *slot.window.Minutes, UsedPercent: *slot.window.Percent, ResetsAt: reset, ObservedAt: at, Source: source})
			}
		}
	}
	if err := patch.Validate(); err != nil {
		return connectorchat.RuntimePatch{}, err
	}
	return patch, nil
}

type nativeRuntimeWindow struct {
	Percent *float64 `json:"used_percent"`
	Minutes *int64   `json:"window_minutes"`
	Reset   *int64   `json:"resets_at"`
}

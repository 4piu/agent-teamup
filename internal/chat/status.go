package chat

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"
)

const (
	maxAgentDiagnosticBytes = 512
)

var reasonCodePattern = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)

type preparedAgentStatus struct {
	status    CurrentAgentStatus
	canonical []byte
	runtime   map[string]runtimeItem
}

func validateReason(reason *Reason, required bool) error {
	if reason == nil {
		if required {
			return fmt.Errorf("%w: specific reason is required", ErrInvalidRequest)
		}
		return nil
	}
	if !reasonCodePattern.MatchString(reason.Code) || !validBoundedText(reason.Summary, maxAgentDiagnosticBytes, true) {
		return fmt.Errorf("%w: invalid reason", ErrInvalidRequest)
	}
	if reason.RetryAt != nil {
		t := reason.RetryAt.UTC()
		reason.RetryAt = &t
	}
	return nil
}
func cloneReason(reason *Reason) *Reason {
	if reason == nil {
		return nil
	}
	result := *reason
	if reason.RetryAt != nil {
		t := *reason.RetryAt
		result.RetryAt = &t
	}
	return &result
}
func prepareAgentStatus(memberID string, request AgentStatusRequest, nowUTC time.Time, config LiveConfig) (preparedAgentStatus, error) {
	switch request.Status {
	case "idle", "busy", "waiting", "unavailable", "unknown":
	default:
		return preparedAgentStatus{}, fmt.Errorf("%w: invalid agent status", ErrInvalidRequest)
	}
	request.Reason = cloneReason(request.Reason)
	if err := validateReason(request.Reason, request.Status == "unavailable" || request.Status == "waiting"); err != nil {
		return preparedAgentStatus{}, err
	}
	if (request.Status == "idle" || request.Status == "busy" || request.Status == "waiting") && (request.ObservedAt == nil || request.ObservedAt.IsZero()) {
		return preparedAgentStatus{}, fmt.Errorf("%w: idle, busy or waiting status requires evidence time", ErrInvalidRequest)
	}
	// Decision: a published status is the last observed native state and
	// stays current until a newer dated publication; offline
	// members retain it as historical. It does not expire with time.
	// Serves: readers see the last observation
	// and its time instead of unknown. Evidence: most connectors publish only
	// on native lifecycle events, so a time limit expired unchanged states.
	// Alternatives: a TTL (arbitrary), re-stamping old observations (fake
	// evidence). Cost: a missed transition stays shown until the next
	// observation; observed_at tells its age, not a duration in the state.
	var observed *time.Time
	if request.ObservedAt != nil {
		t := request.ObservedAt.UTC()
		observed = &t
		if t.After(nowUTC.Add(config.EvidenceFutureSkew)) {
			return preparedAgentStatus{}, fmt.Errorf("%w: observation is too far in the future", ErrInvalidRequest)
		}
	} else {
		// A state without an observation time carries no evidence: it is
		// recorded as unknown, without its reason.
		request.Status, request.Reason = "unknown", nil
	}
	hold := request.LimitHold.Clone()
	if hold != nil {
		if hold.Since.IsZero() || hold.RetryAt.Before(hold.Since) ||
			hold.Since.After(nowUTC.Add(config.EvidenceFutureSkew)) ||
			observed == nil || request.Status != "unavailable" || request.Reason == nil || request.Reason.Code != "usage_limited" {
			return preparedAgentStatus{}, fmt.Errorf("%w: invalid usage-limit hold", ErrInvalidRequest)
		}
		hold.Since, hold.RetryAt = hold.Since.UTC(), hold.RetryAt.UTC()
		if hold.ResetsAt != nil {
			reset := hold.ResetsAt.UTC()
			hold.ResetsAt = &reset
		}
	}
	runtime, err := prepareRuntime(request.Runtime, nowUTC, config.EvidenceFutureSkew)
	if err != nil {
		return preparedAgentStatus{}, err
	}
	status := CurrentAgentStatus{LimitHold: hold, MemberID: memberID, Status: request.Status, Reason: request.Reason, ObservedAt: observed, NativeSupport: request.NativeSupport, PublishedAt: nowUTC, Runtime: runtimeDocument(runtime, true, "")}
	canonical, err := json.Marshal(status)
	return preparedAgentStatus{status: status, canonical: canonical, runtime: runtime}, err
}
func validBoundedText(value string, maximum int, required bool) bool {
	return utf8.ValidString(value) && len(value) <= maximum && (!required || len(value) > 0)
}

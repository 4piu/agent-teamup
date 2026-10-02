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
	maxAgentSchemaBytes     = 16 << 10
)

var reasonCodePattern = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)

type preparedAgentStatus struct {
	status    CurrentAgentStatus
	canonical []byte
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
	if request.Methods != nil || request.WorkState != "" || request.Availability.State != "" || !request.Availability.EvidenceAt.IsZero() {
		return preparedAgentStatus{}, fmt.Errorf("%w: method and legacy availability publications are unsupported", ErrInvalidRequest)
	}
	switch request.Status {
	case "idle", "busy", "unavailable", "unknown":
	default:
		return preparedAgentStatus{}, fmt.Errorf("%w: invalid agent status", ErrInvalidRequest)
	}
	request.Reason = cloneReason(request.Reason)
	if err := validateReason(request.Reason, request.Status == "unavailable"); err != nil {
		return preparedAgentStatus{}, err
	}
	if (request.Status == "idle" || request.Status == "busy") && (request.ObservedAt == nil || request.ObservedAt.IsZero()) {
		return preparedAgentStatus{}, fmt.Errorf("%w: idle or busy status requires evidence time", ErrInvalidRequest)
	}
	freshUntil := nowUTC.Add(config.StatusFreshness)
	var observed *time.Time
	if request.ObservedAt != nil {
		t := request.ObservedAt.UTC()
		observed = &t
		if t.After(nowUTC.Add(config.EvidenceFutureSkew)) {
			return preparedAgentStatus{}, fmt.Errorf("%w: observation is too far in the future", ErrInvalidRequest)
		}
		if end := t.Add(config.StatusFreshness); end.Before(freshUntil) {
			freshUntil = end
		}
	} else {
		freshUntil = nowUTC
	}
	status := CurrentAgentStatus{MemberID: memberID, Status: request.Status, Reason: request.Reason, ObservedAt: observed, NativeSupport: request.NativeSupport, PublishedAt: nowUTC, FreshUntil: freshUntil}
	canonical, err := json.Marshal(status)
	return preparedAgentStatus{status: status, canonical: canonical}, err
}
func validBoundedText(value string, maximum int, required bool) bool {
	return utf8.ValidString(value) && len(value) <= maximum && (!required || len(value) > 0)
}

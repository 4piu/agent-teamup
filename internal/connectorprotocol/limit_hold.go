package connectorprotocol

import "time"

// LimitHold is the public view of an open owner-run usage-limit hold.
type LimitHold struct {
	Since    time.Time  `json:"since"`
	ResetsAt *time.Time `json:"resets_at"`
	RetryAt  time.Time  `json:"retry_at"`
}

func (h *LimitHold) Clone() *LimitHold {
	if h == nil {
		return nil
	}
	result := *h
	if h.ResetsAt != nil {
		reset := *h.ResetsAt
		result.ResetsAt = &reset
	}
	return &result
}

func (h *LimitHold) Equal(other *LimitHold) bool {
	if h == nil || other == nil {
		return h == other
	}
	if !h.Since.Equal(other.Since) || !h.RetryAt.Equal(other.RetryAt) {
		return false
	}
	if h.ResetsAt == nil || other.ResetsAt == nil {
		return h.ResetsAt == other.ResetsAt
	}
	return h.ResetsAt.Equal(*other.ResetsAt)
}

const MemberLimitRetry = "member.limit_retry"

type LimitRetryEvent struct {
	Type     string `json:"type"`
	MemberID string `json:"member_id"`
}

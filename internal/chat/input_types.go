package chat

import (
	"errors"
	"time"
)

var (
	ErrInputBusy     = errors.New("recipient has an unfinished input")
	ErrInputNotReady = errors.New("recipient cannot start input at this boundary")
	ErrInputClosed   = errors.New("input is finished and not executable")
	ErrInputConsumed = errors.New("input was consumed by channel deletion")
)

type Reason struct {
	Code    string     `json:"code"`
	Summary string     `json:"summary"`
	RetryAt *time.Time `json:"retry_at"`
}
type NativeSupport struct {
	Start     bool `json:"start"`
	Queue     bool `json:"queue"`
	Steer     bool `json:"steer"`
	Interrupt bool `json:"interrupt"`
}
type PriorityResult struct {
	Action  string  `json:"action"`
	Outcome string  `json:"outcome"`
	Reason  *Reason `json:"reason"`
}
type RecipientResult struct {
	RecipientMemberID string
	DeliveryID        *string
	Disposition       string
	QueueLocation     *string
	PriorityResult    *PriorityResult
	Recipient         Member
	Reason            *Reason
}
type StartDeliveryInputRequest struct {
	IdempotencyKey   string `json:"-"`
	Kind             string `json:"kind"`
	DeliveryID       string `json:"delivery_id,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
}
type DeliveryInput struct {
	ID                string        `json:"id"`
	RecipientMemberID string        `json:"recipient_member_id"`
	Kind              string        `json:"kind"`
	Priority          string        `json:"priority"`
	State             string        `json:"state"`
	Revision          int64         `json:"revision"`
	DeliveryCount     int           `json:"delivery_count"`
	CreatedAt         time.Time     `json:"created_at"`
	Receipt           *InputReceipt `json:"receipt"`
}
type StartDeliveryInputResult struct {
	Input    *DeliveryInput `json:"input"`
	Replayed bool           `json:"idempotency_replayed"`
}
type DeliveryInputMessage struct {
	Index      int64              `json:"index"`
	DeliveryID string             `json:"delivery_id"`
	Message    Message            `json:"message"`
	Names      DeliveryInputNames `json:"names"`
}

// DeliveryInputNames carries current display names for presentation only.
// Names are mutable aliases; IDs in Message remain the routing identity.
type DeliveryInputNames struct {
	Sender     string            `json:"sender"`
	Channel    string            `json:"channel"`
	Recipients map[string]string `json:"recipients"`
}
type DeliveryInputPage struct {
	InputID        string                 `json:"input_id"`
	Messages       []DeliveryInputMessage `json:"messages"`
	NextAfterIndex *int64                 `json:"next_after_index"`
}
type FinishDeliveryInputRequest struct {
	ExpectedRevision  int64           `json:"expected_revision"`
	Outcome           string          `json:"outcome"`
	Boundary          string          `json:"boundary"`
	Reason            *Reason         `json:"reason"`
	PriorityResult    *PriorityResult `json:"priority_result"`
	NativeCorrelation *string         `json:"native_correlation"`
}
type InputReceipt struct {
	Outcome           string                 `json:"outcome"`
	Boundary          string                 `json:"boundary"`
	Reason            *Reason                `json:"reason"`
	PriorityResult    *PriorityResult        `json:"priority_result"`
	NativeCorrelation *string                `json:"native_correlation"`
	FinishedAt        time.Time              `json:"finished_at"`
	Deliveries        []InputDeliveryReceipt `json:"deliveries"`
}
type InputDeliveryReceipt struct {
	DeliveryID string        `json:"delivery_id"`
	State      DeliveryState `json:"state"`
	Reason     *Reason       `json:"reason"`
}
type FinishDeliveryInputResult struct {
	Input    DeliveryInput `json:"input"`
	Replayed bool          `json:"idempotency_replayed"`
}
type ClearQueueResult struct {
	MemberID               string   `json:"member_id"`
	CancelledDeliveryIDs   []string `json:"cancelled_delivery_ids"`
	CancelledCount         int      `json:"cancelled_count"`
	ExcludedExecutingCount int      `json:"excluded_executing_count"`
	Replayed               bool     `json:"idempotency_replayed"`
}

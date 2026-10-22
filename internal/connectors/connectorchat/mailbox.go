package connectorchat

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

// MailboxRequest selects unread entries in ascending project-sequence order.
// It has no backward cursor: reading a mailbox does not advance read state.
type MailboxRequest struct {
	AfterSequence int64  `json:"after_sequence,omitempty" jsonschema:"read unread entries after this project sequence; omit to start at the oldest unread entry"`
	ChannelID     string `json:"channel_id,omitempty" jsonschema:"optional full channel ID; excludes private notices"`
	Limit         int    `json:"limit,omitempty" jsonschema:"maximum raw entries from 1 through 100; the model result may contain fewer to fit its byte budget"`
}

// MailboxPage is the full HTTP page, before model-facing projection. Message
// and notice documents retain all their fields; their sequences determine the
// mixed-page order. A renderer's continuation must use its last presented item,
// not NextAfterSequence when it withholds part of this page.
type MailboxPage struct {
	Messages          []map[string]any `json:"messages"`
	Notices           []map[string]any `json:"notices"`
	HasMore           bool             `json:"has_more"`
	NextAfterSequence int64            `json:"next_after_sequence"`
	UnreadTotal       int64            `json:"unread_total"`
	UnreadPriority    int64            `json:"unread_priority"`
	UnreadNotices     int64            `json:"unread_notices"`
}

type MailboxSender struct {
	MemberID string `json:"member_id"`
	Label    string `json:"label"`
}

// MailboxSummary contains bounded hints, never message content. Counts refer
// to the whole mailbox, including notices, independently of a page's filter.
type MailboxSummary struct {
	UnreadTotal    int64           `json:"unread_total"`
	UnreadPriority int64           `json:"unread_priority"`
	UnreadNotices  int64           `json:"unread_notices"`
	Senders        []MailboxSender `json:"senders"`
	PriorityIDs    []string        `json:"priority_ids"`
	More           bool            `json:"more"`
}

// MailboxWake is a live, content-free hint to read the inbox. Generation is
// assigned by the receiving room, never sent by the server. A submitter must
// check that generation is still current before passing the hint to a harness.
type MailboxWake struct {
	WakeID    string `json:"wake_id"`
	Type      string `json:"type"`
	MemberID  string `json:"member_id"`
	SessionID string `json:"session_id"`
	Kind      string `json:"kind"`
	Reason    string `json:"reason"`
	MailboxSummary
	Generation  uint64 `json:"-"`
	ProjectRoot string `json:"-"`
}

// MailboxAcknowledgment reports each distinct ID in first-occurrence order.
// Closed and not_found are outcomes, not acknowledgments of those entries.
type MailboxAcknowledgment struct {
	Items []MailboxAcknowledgedItem `json:"items"`
}

type MailboxAcknowledgedItem struct {
	ID             string     `json:"id"`
	State          string     `json:"state"`
	SeenAt         *time.Time `json:"seen_at,omitempty"`
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
	ClosedReason   string     `json:"closed_reason,omitempty"`
}

type MailboxSeen struct {
	Items []MailboxSeenItem `json:"items"`
}

type MailboxSeenItem struct {
	ID     string     `json:"id"`
	State  string     `json:"state"`
	SeenAt *time.Time `json:"seen_at,omitempty"`
}

func EncodeMailboxSeen(ids []string) ([]byte, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, errors.New("seen ids must contain between 1 and 100 message IDs")
	}
	for _, id := range ids {
		if identity.Validate(id, "msg") != nil {
			return nil, errors.New("seen ids must contain only message IDs")
		}
	}
	return json.Marshal(struct {
		IDs []string `json:"ids"`
	}{IDs: ids})
}

func MailboxQuery(input MailboxRequest) (string, error) {
	if input.AfterSequence < 0 {
		return "", errors.New("after_sequence cannot be negative")
	}
	if input.Limit < 0 || input.Limit > 100 {
		return "", errors.New("limit must be between 1 and 100 when set")
	}
	query := url.Values{"after_sequence": {strconv.FormatInt(input.AfterSequence, 10)}}
	if input.ChannelID != "" {
		query.Set("channel_id", input.ChannelID)
	}
	if input.Limit != 0 {
		query.Set("limit", strconv.Itoa(input.Limit))
	}
	return query.Encode(), nil
}

// EncodeMailboxAcknowledgment names individual processed entries. It never
// derives an acknowledgment from a page cursor or marks skipped entries read.
func EncodeMailboxAcknowledgment(ids []string) ([]byte, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, errors.New("ids must contain between 1 and 100 message or notice IDs")
	}
	for _, id := range ids {
		if identity.Validate(id, "msg") != nil && identity.Validate(id, "ntc") != nil {
			return nil, errors.New("ids must contain only message or notice IDs")
		}
	}
	return json.Marshal(struct {
		IDs []string `json:"ids"`
	}{IDs: ids})
}

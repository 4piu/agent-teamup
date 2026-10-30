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
	AfterSequence int64  `json:"after_sequence,omitempty" jsonschema:"read unseen messages after this project sequence; omit to start at the oldest unseen message"`
	ChannelID     string `json:"channel_id,omitempty" jsonschema:"optional full channel ID"`
	Limit         int    `json:"limit,omitempty" jsonschema:"maximum raw entries from 1 through 100; the model result may contain fewer to fit its byte budget"`
}

// MailboxPage is the full HTTP page before model-facing projection. Message
// sequences determine page order. A renderer's continuation uses its last presented item,
// not NextAfterSequence when it withholds part of this page.
type MailboxPage struct {
	Messages          []map[string]any `json:"messages"`
	HasMore           bool             `json:"has_more"`
	NextAfterSequence int64            `json:"next_after_sequence"`
	UnseenTotal       int64            `json:"unseen_total"`
	UnseenUrgent      int64            `json:"unseen_urgent"`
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

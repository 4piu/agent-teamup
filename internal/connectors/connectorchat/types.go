// Package connectorchat defines the provider-neutral chat model shared by
// first-party harness connectors. It contains no native identity, lifecycle,
// or delivery execution policy.
package connectorchat

import (
	"time"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

// Member is the ordinary roster projection shared by the API and agent tools.
// Activity, room membership, delivery Pause, and controller mode are independent.
type Member struct {
	ID             string          `json:"id"`
	AuthorityEpoch int64           `json:"authority_epoch"`
	Kind           string          `json:"kind"`
	DisplayName    string          `json:"display_name"`
	Membership     string          `json:"membership"`
	Presence       string          `json:"presence"`
	Activity       *MemberActivity `json:"activity"`
	Runtime        *MemberRuntime  `json:"runtime"`
	MailPaused     bool            `json:"mail_paused"`
	LastOnlineAt   *time.Time      `json:"last_online_at"`
	ControlMode    *string         `json:"control_mode"`
	Worker         *MemberWorker   `json:"worker"`
	// HumanStatus is a human's own status (available, busy or away); null
	// for an agent. It informs; nothing about delivery depends on it.
	HumanStatus *struct {
		State string `json:"state"`
	} `json:"human_status"`
}

// MemberWorker carries the host-owned state used by native landing gates.
// The room's complete worker projection remains available in rendered tools.
type MemberWorker struct {
	State    string  `json:"state"`
	SubState *string `json:"sub_state"`
}

// MemberActivity is an agent's last observed state. Historical marks the last
// observation of an earlier session, shown while the member is offline or its
// new session has not published yet.
type MemberActivity struct {
	Status     string     `json:"status"`
	Reason     *Reason    `json:"reason"`
	ObservedAt *time.Time `json:"observed_at"`
	Historical bool       `json:"historical"`
}

type Attachment struct {
	AuthorityEpoch int64         `json:"authority_epoch"`
	MemberID       string        `json:"member_id"`
	NativeSubject  string        `json:"native_subject"`
	ChannelIDs     []string      `json:"channel_ids"`
	Instructions   []Instruction `json:"instructions"`
}

type Instruction struct {
	ChannelID string `json:"channel_id"`
	Text      string `json:"text"`
	Revision  int64  `json:"revision"`
	Removed   bool   `json:"removed,omitempty"`
}

type HistoryRequest struct {
	Query              string `json:"query,omitempty" jsonschema:"search words, quoted phrases or trailing-star prefixes; all terms must match; at most 8192 UTF-8 bytes"`
	AfterSequence      *int64 `json:"after_sequence,omitempty" jsonschema:"read messages after this durable sequence"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty" jsonschema:"read the newest page at or before this durable sequence"`
	Limit              int    `json:"limit,omitempty" jsonschema:"page size from 1 through 100"`
	ChannelID          string `json:"channel_id,omitempty"`
	SenderMemberID     string `json:"sender_member_id,omitempty"`
	RecipientMemberID  string `json:"recipient_member_id,omitempty"`
	ReplyToMessageID   string `json:"reply_to_message_id,omitempty"`
	Priority           string `json:"priority,omitempty"`
}

type SendRequest struct {
	IdempotencyKey     string                        `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value when retrying an uncertain tool call"`
	ChannelID          string                        `json:"channel_id"`
	RecipientMemberIDs []string                      `json:"recipient_member_ids"`
	Text               string                        `json:"text"`
	Format             string                        `json:"format,omitempty" jsonschema:"text/markdown or text/plain; defaults to text/markdown"`
	Priority           string                        `json:"priority,omitempty" jsonschema:"urgent, normal or low; defaults to normal. Urgent requests best-effort steering; low waits for another wake/read or its due reminder"`
	ReplyToMessageID   string                        `json:"reply_to_message_id,omitempty" jsonschema:"optional message ID to reply to; recipients and channel remain explicit"`
	ReplyBy            *string                       `json:"reply_by,omitempty" jsonschema:"optional RFC 3339 reply deadline"`
	ReplyWithinMS      *int64                        `json:"reply_within_ms,omitempty" jsonschema:"optional positive reply deadline duration in milliseconds"`
	AcknowledgeIDs     messagewire.AcknowledgmentIDs `json:"acknowledge_ids,omitempty" jsonschema:"optional message or private-notice IDs handled by this reply; acknowledged atomically only when the send is accepted"`
	AttachmentPaths    []string                      `json:"attachment_paths,omitempty" jsonschema:"optional absolute paths of files to attach, in order; text may then be empty. Each file is at most the project's max_attachment_bytes and a message carries at most max_message_attachments; a refusal names the limit. A retry with the same idempotency_key must attach the same unchanged files"`
	QuestionBatch      *QuestionBatchInput           `json:"question_batch,omitempty" jsonschema:"optional questions for one recipient, answered all at once with question_batch_submit; the questions share max_message_bytes with the text"`
	Mentions           MentionInputs                 `json:"mentions,omitempty" jsonschema:"optional mentions: for each @member or #channel you address or refer to in text, the mention's exact text and the member_id or channel_id it names, plus occurrence when the same text appears more than once"`
}

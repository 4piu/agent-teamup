// Package connectorchat defines the provider-neutral chat model shared by
// first-party harness connectors. It contains no native identity, lifecycle,
// or delivery execution policy.
package connectorchat

type Attachment struct {
	MemberID      string        `json:"member_id"`
	NativeSubject string        `json:"native_subject"`
	ChannelIDs    []string      `json:"channel_ids"`
	Instructions  []Instruction `json:"instructions"`
}

type Instruction struct {
	ChannelID string `json:"channel_id"`
	Text      string `json:"text"`
	Revision  int64  `json:"revision"`
	Removed   bool   `json:"removed,omitempty"`
}

type HistoryRequest struct {
	AfterSequence      *int64 `json:"after_sequence,omitempty" jsonschema:"read messages after this durable sequence"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty" jsonschema:"read the newest page at or before this durable sequence"`
	Limit              int    `json:"limit,omitempty" jsonschema:"page size from 1 through 100"`
	ChannelID          string `json:"channel_id,omitempty"`
	SenderMemberID     string `json:"sender_member_id,omitempty"`
	RecipientMemberID  string `json:"recipient_member_id,omitempty"`
	ReplyToMessageID   string `json:"reply_to_message_id,omitempty"`
	Importance         string `json:"importance,omitempty"`
}

type DeliverySelection struct {
	MethodID        string         `json:"method_id"`
	ContractVersion int64          `json:"contract_version"`
	Arguments       map[string]any `json:"arguments"`
}

type SendRequest struct {
	IdempotencyKey     string             `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value when retrying an uncertain tool call"`
	ChannelID          string             `json:"channel_id"`
	RecipientMemberIDs []string           `json:"recipient_member_ids"`
	Text               string             `json:"text"`
	Format             string             `json:"format,omitempty" jsonschema:"text/plain or text/markdown; defaults to text/plain"`
	Importance         string             `json:"importance,omitempty" jsonschema:"low, normal, high, or critical; defaults to normal"`
	ReplyToMessageID   string             `json:"reply_to_message_id,omitempty"`
	CorrelationID      string             `json:"correlation_id,omitempty"`
	AllowOfflineAgent  bool               `json:"allow_offline_agent,omitempty"`
	Delivery           *DeliverySelection `json:"delivery,omitempty" jsonschema:"required when a recipient needs native agent delivery"`
}

type ReplyRequest struct {
	IdempotencyKey     string             `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value when retrying an uncertain tool call"`
	MessageID          string             `json:"message_id" jsonschema:"message being replied to"`
	ChannelID          string             `json:"channel_id"`
	RecipientMemberIDs []string           `json:"recipient_member_ids"`
	Text               string             `json:"text"`
	Format             string             `json:"format,omitempty"`
	Importance         string             `json:"importance,omitempty"`
	CorrelationID      string             `json:"correlation_id,omitempty"`
	AllowOfflineAgent  bool               `json:"allow_offline_agent,omitempty"`
	Delivery           *DeliverySelection `json:"delivery,omitempty"`
}

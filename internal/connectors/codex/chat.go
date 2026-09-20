package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

type historyRequest struct {
	AfterSequence      *int64 `json:"after_sequence,omitempty" jsonschema:"read messages after this durable sequence"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty" jsonschema:"read the newest page at or before this durable sequence"`
	Limit              int    `json:"limit,omitempty" jsonschema:"page size from 1 through 100"`
	ChannelID          string `json:"channel_id,omitempty"`
	SenderMemberID     string `json:"sender_member_id,omitempty"`
	RecipientMemberID  string `json:"recipient_member_id,omitempty"`
	ReplyToMessageID   string `json:"reply_to_message_id,omitempty"`
	Importance         string `json:"importance,omitempty"`
}

type deliverySelection struct {
	MethodID        string         `json:"method_id"`
	ContractVersion int64          `json:"contract_version"`
	Arguments       map[string]any `json:"arguments"`
}

type sendRequest struct {
	IdempotencyKey     string             `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value when retrying an uncertain tool call"`
	ChannelID          string             `json:"channel_id"`
	RecipientMemberIDs []string           `json:"recipient_member_ids"`
	Text               string             `json:"text"`
	Format             string             `json:"format,omitempty" jsonschema:"text/plain or text/markdown; defaults to text/plain"`
	Importance         string             `json:"importance,omitempty" jsonschema:"low, normal, high, or critical; defaults to normal"`
	ReplyToMessageID   string             `json:"reply_to_message_id,omitempty"`
	CorrelationID      string             `json:"correlation_id,omitempty"`
	AllowOfflineAgent  bool               `json:"allow_offline_agent,omitempty"`
	Delivery           *deliverySelection `json:"delivery,omitempty" jsonschema:"required when a recipient needs native agent delivery"`
}

type replyRequest struct {
	IdempotencyKey     string             `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value when retrying an uncertain tool call"`
	MessageID          string             `json:"message_id" jsonschema:"message being replied to"`
	ChannelID          string             `json:"channel_id"`
	RecipientMemberIDs []string           `json:"recipient_member_ids"`
	Text               string             `json:"text"`
	Format             string             `json:"format,omitempty"`
	Importance         string             `json:"importance,omitempty"`
	CorrelationID      string             `json:"correlation_id,omitempty"`
	AllowOfflineAgent  bool               `json:"allow_offline_agent,omitempty"`
	Delivery           *deliverySelection `json:"delivery,omitempty"`
}

func (room *localRoom) snapshot(ctx context.Context) (map[string]any, error) {
	return room.getObject(ctx, "/v1/snapshot")
}

func (room *localRoom) history(ctx context.Context, input historyRequest, inbox bool) (map[string]any, error) {
	if input.AfterSequence != nil && input.AtOrBeforeSequence != nil {
		return nil, errors.New("after_sequence and at_or_before_sequence are mutually exclusive")
	}
	if (input.AfterSequence != nil && *input.AfterSequence < 0) ||
		(input.AtOrBeforeSequence != nil && *input.AtOrBeforeSequence < 0) {
		return nil, errors.New("message sequence cannot be negative")
	}
	if input.Limit < 0 || input.Limit > 100 {
		return nil, errors.New("limit must be between 1 and 100 when set")
	}
	query := url.Values{}
	if input.AfterSequence != nil {
		query.Set("after_sequence", strconv.FormatInt(*input.AfterSequence, 10))
	} else if input.AtOrBeforeSequence != nil {
		query.Set("at_or_before_sequence", strconv.FormatInt(*input.AtOrBeforeSequence, 10))
	} else {
		snapshot, err := room.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		watermark, ok := interfaceInt64(snapshot["through_sequence"])
		if !ok {
			return nil, errors.New("Teamup snapshot omitted its durable watermark")
		}
		query.Set("at_or_before_sequence", strconv.FormatInt(watermark, 10))
	}
	if input.Limit != 0 {
		query.Set("limit", strconv.Itoa(input.Limit))
	}
	for name, value := range map[string]string{
		"channel_id": input.ChannelID, "sender_member_id": input.SenderMemberID,
		"recipient_member_id": input.RecipientMemberID, "reply_to_message_id": input.ReplyToMessageID,
		"importance": input.Importance,
	} {
		if value != "" {
			query.Set(name, value)
		}
	}
	path := "/v1/messages"
	if inbox {
		path = "/v1/members/" + url.PathEscape(room.attachment.MemberID) + "/inbox"
	}
	return room.getObject(ctx, path+"?"+query.Encode())
}

func (room *localRoom) send(ctx context.Context, input sendRequest) (map[string]any, error) {
	if input.IdempotencyKey == "" || input.ChannelID == "" || len(input.RecipientMemberIDs) == 0 || input.Text == "" {
		return nil, errors.New("idempotency_key, channel_id, recipient_member_ids, and text are required")
	}
	if !validIdempotencyKey(input.IdempotencyKey) {
		return nil, errors.New("idempotency_key must be 1-128 ASCII letters, digits, '.', '_', '~', or '-'")
	}
	if input.Format == "" {
		input.Format = "text/plain"
	}
	if input.Format != "text/plain" && input.Format != "text/markdown" {
		return nil, errors.New("format must be text/plain or text/markdown")
	}
	if input.Importance == "" {
		input.Importance = "normal"
	}
	request := map[string]any{
		"channel_id": input.ChannelID, "recipient_member_ids": input.RecipientMemberIDs,
		"importance": input.Importance, "content": map[string]string{"format": input.Format, "text": input.Text},
	}
	if input.ReplyToMessageID != "" {
		request["reply_to_message_id"] = input.ReplyToMessageID
	}
	if input.CorrelationID != "" {
		request["correlation_id"] = input.CorrelationID
	}
	if input.AllowOfflineAgent {
		request["offline_agent_behavior"] = "inbox_only"
	}
	if input.Delivery != nil {
		if input.Delivery.MethodID == "" || input.Delivery.ContractVersion < 1 {
			return nil, errors.New("delivery method_id and a positive contract_version are required")
		}
		if input.Delivery.Arguments == nil {
			input.Delivery.Arguments = map[string]any{}
		}
		request["agent_delivery"] = input.Delivery
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	key := input.IdempotencyKey
	var response map[string]any
	for attempt := 0; attempt < 2; attempt++ {
		response = nil
		err = localRequestHeaders(ctx, room.client, http.MethodPost, "/v1/messages", body, room.handle,
			map[string]string{"Idempotency-Key": key}, &response)
		if err == nil {
			if response == nil {
				return nil, errors.New("Teamup API returned an empty message response")
			}
			response["idempotency_key"] = key
			return response, nil
		}
		var apiError *localAPIError
		if errors.As(err, &apiError) {
			break
		}
	}
	return nil, err
}

func (room *localRoom) acknowledge(ctx context.Context, throughSequence int64) (map[string]any, error) {
	if throughSequence < 0 {
		return nil, errors.New("through_sequence cannot be negative")
	}
	body, _ := json.Marshal(map[string]int64{"through_sequence": throughSequence})
	var response map[string]any
	err := localRequest(ctx, room.client, http.MethodPut,
		"/v1/members/"+url.PathEscape(room.attachment.MemberID)+"/inbox-cursor", body, room.handle, &response)
	return response, err
}

func (room *localRoom) getObject(ctx context.Context, path string) (map[string]any, error) {
	var response map[string]any
	if err := localRequest(ctx, room.client, http.MethodGet, path, nil, room.handle, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func validIdempotencyKey(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' ||
			char >= '0' && char <= '9' || char == '.' || char == '_' || char == '~' || char == '-' {
			continue
		}
		return false
	}
	return true
}

func interfaceInt64(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseInt(string(number), 10, 64)
	return parsed, err == nil && parsed >= 0
}

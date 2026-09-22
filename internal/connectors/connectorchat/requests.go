package connectorchat

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
)

// HistoryQuery validates a connector history request and produces the stable
// core query string. Watermark is required only when neither explicit cursor
// is present, keeping snapshot acquisition in the caller's room session.
func HistoryQuery(input HistoryRequest, watermark *int64) (string, error) {
	if input.AfterSequence != nil && input.AtOrBeforeSequence != nil {
		return "", errors.New("after_sequence and at_or_before_sequence are mutually exclusive")
	}
	if (input.AfterSequence != nil && *input.AfterSequence < 0) ||
		(input.AtOrBeforeSequence != nil && *input.AtOrBeforeSequence < 0) {
		return "", errors.New("message sequence cannot be negative")
	}
	if input.Limit < 0 || input.Limit > 100 {
		return "", errors.New("limit must be between 1 and 100 when set")
	}
	query := url.Values{}
	if input.AfterSequence != nil {
		query.Set("after_sequence", strconv.FormatInt(*input.AfterSequence, 10))
	} else if input.AtOrBeforeSequence != nil {
		query.Set("at_or_before_sequence", strconv.FormatInt(*input.AtOrBeforeSequence, 10))
	} else {
		if watermark == nil || *watermark < 0 {
			return "", errors.New("Teamup snapshot omitted its durable watermark")
		}
		query.Set("at_or_before_sequence", strconv.FormatInt(*watermark, 10))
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
	return query.Encode(), nil
}

func EncodeSend(input SendRequest) ([]byte, string, error) {
	if input.IdempotencyKey == "" || input.ChannelID == "" || len(input.RecipientMemberIDs) == 0 || input.Text == "" {
		return nil, "", errors.New("idempotency_key, channel_id, recipient_member_ids, and text are required")
	}
	if !ValidIdempotencyKey(input.IdempotencyKey) {
		return nil, "", errors.New("idempotency_key must be 1-128 ASCII letters, digits, '.', '_', '~', or '-'")
	}
	if input.Format == "" {
		input.Format = "text/plain"
	}
	if input.Format != "text/plain" && input.Format != "text/markdown" {
		return nil, "", errors.New("format must be text/plain or text/markdown")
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
			return nil, "", errors.New("delivery method_id and a positive contract_version are required")
		}
		if input.Delivery.Arguments == nil {
			input.Delivery.Arguments = map[string]any{}
		}
		request["agent_delivery"] = input.Delivery
	}
	body, err := json.Marshal(request)
	return body, input.IdempotencyKey, err
}

func EncodeAcknowledgement(throughSequence int64) ([]byte, error) {
	if throughSequence < 0 {
		return nil, errors.New("through_sequence cannot be negative")
	}
	return json.Marshal(map[string]int64{"through_sequence": throughSequence})
}

func ValidIdempotencyKey(value string) bool {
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

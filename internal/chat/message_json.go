package chat

import "encoding/json"

func (message Message) MarshalJSON() ([]byte, error) {
	var reply *string
	if message.ReplyToMessageID != "" {
		reply = &message.ReplyToMessageID
	}
	return json.Marshal(struct {
		ID               string   `json:"id"`
		AcceptedSequence int64    `json:"accepted_sequence"`
		SenderMemberID   string   `json:"sender_member_id"`
		ChannelID        string   `json:"channel_id"`
		RecipientIDs     []string `json:"recipient_member_ids"`
		Priority         string   `json:"priority"`
		Content          struct {
			Format string `json:"format"`
			Text   string `json:"text"`
		} `json:"content"`
		Reply     *string         `json:"reply_to_message_id"`
		Selector  json.RawMessage `json:"selector_provenance"`
		CreatedAt any             `json:"created_at"`
		Source    *BridgeSource   `json:"source"`
	}{message.ID, message.AcceptedSequence, message.SenderMemberID, message.ChannelID, message.RecipientIDs, message.Priority,
		struct {
			Format string `json:"format"`
			Text   string `json:"text"`
		}{message.ContentFormat, message.ContentText}, reply, message.SelectorProvenance, message.CreatedAt, message.Source})
}

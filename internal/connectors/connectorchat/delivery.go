package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type DeliveryDocument struct {
	ID              string          `json:"id"`
	MethodID        string          `json:"method_id"`
	ContractVersion int64           `json:"contract_version"`
	Arguments       json.RawMessage `json:"arguments"`
	State           string          `json:"state"`
	Revision        int64           `json:"revision"`
}

type DeliveryMessage struct {
	ID             string   `json:"id"`
	SenderMemberID string   `json:"sender_member_id"`
	ChannelID      string   `json:"channel_id"`
	Importance     string   `json:"importance"`
	RecipientIDs   []string `json:"recipient_member_ids"`
	Content        struct {
		Format string `json:"format"`
		Text   string `json:"text"`
	} `json:"content"`
}

type StartedDelivery struct {
	Disposition string           `json:"disposition"`
	Delivery    DeliveryDocument `json:"delivery"`
	Message     DeliveryMessage  `json:"message"`
}

type DeliveryOutcome struct {
	State   string
	Code    string
	Summary string
	Result  map[string]any
}

func EmptyJSONObject(raw json.RawMessage) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil || len(value) != 0 {
		return false
	}
	var trailing any
	return decoder.Decode(&trailing) == io.EOF
}

// RenderDeliveryMessage preserves the immutable room-message identity and
// context in the native harness prompt. Native acceptance does not imply that
// the receiving worker completed or acknowledged the requested work.
func RenderDeliveryMessage(message DeliveryMessage) (string, error) {
	if message.ID == "" || message.SenderMemberID == "" || message.ChannelID == "" || message.Content.Text == "" {
		return "", errors.New("incomplete message")
	}
	if message.Content.Format != "text/plain" && message.Content.Format != "text/markdown" {
		return "", errors.New("unsupported message format")
	}
	return fmt.Sprintf("[Teamup message %s]\nChannel: %s\nFrom: %s\nImportance: %s\n\n%s\n\nDelivery through Teamup does not itself require an acknowledgement or reply. If the message requests a response, or you have substantive results, questions, or blockers to report, use Teamup tools to reply to the sender or message other explicit recipients.",
		message.ID, message.ChannelID, message.SenderMemberID, message.Importance, message.Content.Text), nil
}

package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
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
type DeliveryDocument struct {
	ID                string  `json:"id"`
	MessageID         string  `json:"message_id"`
	RecipientMemberID string  `json:"recipient_member_id"`
	CreationSequence  int64   `json:"creation_sequence"`
	Priority          string  `json:"priority"`
	State             string  `json:"state"`
	Revision          int64   `json:"revision"`
	Reason            *Reason `json:"reason"`
}
type DeliveryMessage struct {
	ID                 string          `json:"id"`
	AcceptedSequence   int64           `json:"accepted_sequence"`
	CreatedAt          time.Time       `json:"created_at"`
	SenderMemberID     string          `json:"sender_member_id"`
	ChannelID          string          `json:"channel_id"`
	Priority           string          `json:"priority"`
	RecipientIDs       []string        `json:"recipient_member_ids"`
	ReplyToMessageID   *string         `json:"reply_to_message_id"`
	SelectorProvenance json.RawMessage `json:"selector_provenance"`
	Source             json.RawMessage `json:"source"`
	Content            struct {
		Format string `json:"format"`
		Text   string `json:"text"`
	} `json:"content"`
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
type StartInputRequest struct {
	Kind             string `json:"kind"`
	DeliveryID       string `json:"delivery_id,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
}
type StartedInput struct {
	Input               *DeliveryInput `json:"input"`
	IdempotencyReplayed bool           `json:"idempotency_replayed"`
}
type InputMessage struct {
	Index      int64           `json:"index"`
	DeliveryID string          `json:"delivery_id"`
	Message    DeliveryMessage `json:"message"`
	Names      InputNames      `json:"names"`
}

// InputNames are current display names for presentation only. Routing and
// replies always use the IDs in DeliveryMessage.
type InputNames struct {
	Sender     string            `json:"sender"`
	Channel    string            `json:"channel"`
	Recipients map[string]string `json:"recipients"`
}
type InputMessagePage struct {
	InputID        string         `json:"input_id"`
	Messages       []InputMessage `json:"messages"`
	NextAfterIndex *int64         `json:"next_after_index"`
}
type FinishInputRequest struct {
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
	DeliveryID string  `json:"delivery_id"`
	State      string  `json:"state"`
	Reason     *Reason `json:"reason"`
}
type FinishedInput struct {
	Input               DeliveryInput `json:"input"`
	IdempotencyReplayed bool          `json:"idempotency_replayed"`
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

func RenderDeliveryMessage(message DeliveryMessage, names InputNames) (string, error) {
	if message.ID == "" || message.SenderMemberID == "" || message.ChannelID == "" || message.Content.Text == "" || message.CreatedAt.IsZero() || len(message.RecipientIDs) == 0 {
		return "", errors.New("incomplete original message")
	}
	if message.Content.Format != "text/plain" && message.Content.Format != "text/markdown" {
		return "", errors.New("unsupported message format")
	}
	if message.Priority != "normal" && message.Priority != "priority" {
		return "", errors.New("invalid original message priority")
	}
	reply := ""
	if message.ReplyToMessageID != nil {
		reply = "\nReply to: " + *message.ReplyToMessageID
	}
	recipients := make([]string, 0, len(message.RecipientIDs))
	for _, id := range message.RecipientIDs {
		recipients = append(recipients, namedID(names.Recipients[id], id))
	}
	return fmt.Sprintf("[Teamup message %s]\nAccepted at: %s\nChannel: %s\nFrom: %s\nRecipients: %s\nPriority: %s%s\nFormat: %s\n\n%s", message.ID, message.CreatedAt.UTC().Format(time.RFC3339Nano), namedID(names.Channel, message.ChannelID), namedID(names.Sender, message.SenderMemberID), strings.Join(recipients, ", "), message.Priority, reply, message.Content.Format, message.Content.Text), nil
}

// namedID shows a current name beside its stable ID. Names are not unique and
// may change, so the ID is always present for routing.
func namedID(name, id string) string {
	if name == "" {
		return id
	}
	return fmt.Sprintf("%s (%s)", name, id)
}

// RenderDeliveryInput presents one complete ordered native input. Paging never
// splits the input into several native submissions or removes old content.
func RenderDeliveryInput(input DeliveryInput, messages []InputMessage) (string, error) {
	if input.ID == "" || input.DeliveryCount < 1 || len(messages) != input.DeliveryCount {
		return "", errors.New("incomplete native input snapshot")
	}
	var output strings.Builder
	fmt.Fprintf(&output, "[Teamup input %s: %d messages]\n", input.ID, len(messages))
	for index, item := range messages {
		if item.Index != int64(index+1) || item.DeliveryID == "" {
			return "", errors.New("invalid input message order")
		}
		rendered, err := RenderDeliveryMessage(item.Message, item.Names)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&output, "\n%s\n", rendered)
	}
	output.WriteString("\nDelivery through Teamup does not itself require an acknowledgement or reply. If a message requests a response, or you have substantive results, questions, or blockers to report, use Teamup tools with explicit recipients. Original timestamps are context, not expiration.\n")
	return output.String(), nil
}

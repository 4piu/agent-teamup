package httpapi

import "github.com/4piu/agent-teamup/internal/chat"

type recipientResultDocument struct {
	RecipientMemberID string               `json:"recipient_member_id"`
	DeliveryID        *string              `json:"delivery_id"`
	Disposition       string               `json:"disposition"`
	QueueLocation     *string              `json:"queue_location"`
	PriorityResult    *chat.PriorityResult `json:"priority_result"`
	Recipient         memberDocument       `json:"recipient"`
	Reason            *chat.Reason         `json:"reason"`
}

func recipientResultsToDocuments(values []chat.RecipientResult) []recipientResultDocument {
	result := make([]recipientResultDocument, 0, len(values))
	for _, value := range values {
		result = append(result, recipientResultDocument{RecipientMemberID: value.RecipientMemberID, DeliveryID: value.DeliveryID,
			Disposition: value.Disposition, QueueLocation: value.QueueLocation, PriorityResult: value.PriorityResult,
			Recipient: memberToDocument(value.Recipient), Reason: value.Reason})
	}
	return result
}

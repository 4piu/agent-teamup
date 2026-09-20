package httpapi

import (
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
)

type memberDocument struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	DisplayName  string `json:"display_name"`
	Description  string `json:"description,omitempty"`
	Status       string `json:"status"`
	Revision     int64  `json:"revision"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	DismissedAt  string `json:"dismissed_at,omitempty"`
	LastOnlineAt string `json:"last_online_at,omitempty"`
	Online       bool   `json:"online"`
	Profile      string `json:"profile,omitempty"`
}

type instructionDocument struct {
	ChannelID      string `json:"channel_id"`
	Text           string `json:"text"`
	Revision       int64  `json:"revision"`
	AuthorRole     string `json:"author_role"`
	AuthorMemberID string `json:"author_member_id,omitempty"`
	UpdatedAt      string `json:"updated_at"`
}

func memberToDocument(value chat.Member) memberDocument {
	return memberDocument{
		ID: value.ID, Kind: string(value.Kind), DisplayName: value.DisplayName,
		Description: value.Description, Status: string(value.Status), Revision: value.Revision,
		CreatedAt: formatTime(value.CreatedAt), UpdatedAt: formatTime(value.UpdatedAt),
		DismissedAt: formatOptionalTime(value.DismissedAt), LastOnlineAt: formatOptionalTime(value.LastOnlineAt),
		Online: value.Online, Profile: string(value.Profile),
	}
}

func instructionsToDocuments(values []chat.Instruction) []instructionDocument {
	result := make([]instructionDocument, 0, len(values))
	for _, value := range values {
		result = append(result, instructionDocument{
			ChannelID: value.ChannelID, Text: value.Text, Revision: value.Revision,
			AuthorRole: string(value.AuthorRole), AuthorMemberID: value.AuthorMemberID,
			UpdatedAt: formatTime(value.UpdatedAt),
		})
	}
	return result
}

func formatTime(value time.Time) string { return value.UTC().Format(rfc3339Nano) }

func formatOptionalTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return formatTime(value)
}

package httpapi

import (
	"encoding/json"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

type memberDocument struct {
	ID             string               `json:"id"`
	Kind           string               `json:"kind"`
	DisplayName    string               `json:"display_name"`
	Description    string               `json:"description,omitempty"`
	AvatarSeed     *string              `json:"avatar_seed"`
	AvatarFamily   *string              `json:"avatar_family"`
	Membership     string               `json:"membership"`
	Presence       string               `json:"presence"`
	Activity       *chat.MemberActivity `json:"activity"`
	Runtime        json.RawMessage      `json:"runtime"`
	Worker         *chat.Worker         `json:"worker"`
	MailPaused     *bool                `json:"mail_paused,omitempty"`
	ControlMode    *string              `json:"control_mode"`
	Revision       int64                `json:"revision"`
	AuthorityEpoch int64                `json:"authority_epoch"`
	CreatedAt      string               `json:"created_at"`
	UpdatedAt      string               `json:"updated_at"`
	DismissedAt    string               `json:"dismissed_at,omitempty"`
	LastOnlineAt   *string              `json:"last_online_at"`
	Profile        string               `json:"profile,omitempty"`
	HumanStatus    *humanStatusDocument `json:"human_status"`
	// ConnectorBuildState is read-only: "same", "different" or "unknown" for
	// an online agent's current session, absent otherwise.
	ConnectorBuildState string `json:"connector_build_state,omitempty"`
}

type humanStatusDocument struct {
	State     string `json:"state"`
	Automatic bool   `json:"automatic"`
	UpdatedAt string `json:"updated_at"`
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
	return memberToDocumentFor(value, session.RoleAgent)
}
func memberToDocumentFor(value chat.Member, role session.Role) memberDocument {
	if role != session.RoleOperator {
		chat.RedactWorkerActivity(&value)
	}
	var paused *bool
	if value.Kind == chat.MemberAgent {
		paused = &value.MailPaused
	}
	return memberDocument{
		ID: value.ID, Kind: string(value.Kind), DisplayName: value.DisplayName,
		Description: value.Description, AvatarSeed: optionalString(value.AvatarSeed), AvatarFamily: optionalString(value.AvatarFamily), Membership: string(value.Membership), Presence: value.Presence, Activity: value.Activity, Revision: value.Revision, AuthorityEpoch: value.AuthorityEpoch,
		MailPaused: paused, Worker: value.Worker, ControlMode: optionalString(value.ControlMode),
		CreatedAt: formatTime(value.CreatedAt), UpdatedAt: formatTime(value.UpdatedAt),
		DismissedAt: formatOptionalTime(value.DismissedAt), LastOnlineAt: optionalString(formatOptionalTime(value.LastOnlineAt)),
		Profile: string(value.Profile),
		Runtime: value.Runtime, HumanStatus: humanStatusToDocument(value.HumanStatus),
		ConnectorBuildState: value.ConnectorBuildState,
	}
}

func humanStatusToDocument(value *chat.HumanStatus) *humanStatusDocument {
	if value == nil {
		return nil
	}
	return &humanStatusDocument{State: value.State, Automatic: value.Automatic, UpdatedAt: formatTime(value.UpdatedAt)}
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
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

package chat

import (
	"encoding/json"
	"time"
)

// MarshalJSON exposes the same canonical member fields on every room surface.
func (member Member) MarshalJSON() ([]byte, error) {
	var lastOnline, control, profile, avatar any
	var mailPaused *bool
	var dismissed *time.Time
	if !member.DismissedAt.IsZero() {
		t := member.DismissedAt.UTC()
		dismissed = &t
	}
	if !member.LastOnlineAt.IsZero() {
		lastOnline = member.LastOnlineAt
	}
	if member.AvatarSeed != "" {
		avatar = member.AvatarSeed
	}
	if member.Kind == MemberAgent {
		mailPaused = &member.MailPaused
		control = member.ControlMode
		profile = member.Profile
	}
	return json.Marshal(struct {
		ID             string          `json:"id"`
		Kind           MemberKind      `json:"kind"`
		DisplayName    string          `json:"display_name"`
		Description    string          `json:"description,omitempty"`
		AvatarSeed     any             `json:"avatar_seed"`
		Membership     MemberStatus    `json:"membership"`
		Presence       string          `json:"presence"`
		Activity       *MemberActivity `json:"activity"`
		Runtime        json.RawMessage `json:"runtime"`
		Worker         *Worker         `json:"worker"`
		DeliveryPaused bool            `json:"delivery_paused"`
		MailPaused     *bool           `json:"mail_paused,omitempty"`
		LastOnlineAt   any             `json:"last_online_at"`
		ControlMode    any             `json:"control_mode"`
		Profile        any             `json:"profile,omitempty"`
		Revision       int64           `json:"revision"`
		AuthorityEpoch int64           `json:"authority_epoch"`
		CreatedAt      time.Time       `json:"created_at"`
		UpdatedAt      time.Time       `json:"updated_at"`
		DismissedAt    *time.Time      `json:"dismissed_at,omitempty"`
		HumanStatus    *HumanStatus    `json:"human_status"`
		// Read-only; present only for an online agent's current session.
		ConnectorBuildState string      `json:"connector_build_state,omitempty"`
		WakeHealth          *WakeHealth `json:"wake_health,omitempty"`
	}{member.ID, member.Kind, member.DisplayName, member.Description, avatar, member.Membership, member.Presence, member.Activity, member.Runtime, member.Worker, member.DeliveryPaused, mailPaused, lastOnline, control, profile, member.Revision, member.AuthorityEpoch, member.CreatedAt.UTC(), member.UpdatedAt.UTC(), dismissed, humanStatusUTC(member.HumanStatus), member.ConnectorBuildState, wakeHealthUTC(member.WakeHealth)})
}
func (member LiveMember) MarshalJSON() ([]byte, error) { return json.Marshal(member.Member) }

func humanStatusUTC(status *HumanStatus) *HumanStatus {
	if status == nil {
		return nil
	}
	value := *status
	value.UpdatedAt = value.UpdatedAt.UTC()
	return &value
}

func wakeHealthUTC(value *WakeHealth) *WakeHealth {
	if value == nil {
		return nil
	}
	copy := *value
	copy.OpenedAt, copy.UpdatedAt = copy.OpenedAt.UTC(), copy.UpdatedAt.UTC()
	return &copy
}

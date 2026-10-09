package chat

import (
	"encoding/json"
	"time"
)

// MarshalJSON exposes the same canonical member fields on every room surface.
func (member Member) MarshalJSON() ([]byte, error) {
	var observed, lastOnline, control, profile any
	var dismissed *time.Time
	if !member.DismissedAt.IsZero() {
		t := member.DismissedAt.UTC()
		dismissed = &t
	}
	if member.ObservedAt != nil {
		observed = member.ObservedAt
	}
	if !member.LastOnlineAt.IsZero() {
		lastOnline = member.LastOnlineAt
	}
	if member.Kind == MemberAgent {
		control = member.ControlMode
		profile = member.Profile
	}
	return json.Marshal(struct {
		ID             string       `json:"id"`
		Kind           MemberKind   `json:"kind"`
		DisplayName    string       `json:"display_name"`
		Description    string       `json:"description,omitempty"`
		Membership     MemberStatus `json:"membership"`
		Status         string       `json:"status"`
		DeliveryPaused bool         `json:"delivery_paused"`
		Reason         *Reason      `json:"reason"`
		ObservedAt     any          `json:"observed_at"`
		LastOnlineAt   any          `json:"last_online_at"`
		ControlMode    any          `json:"control_mode"`
		Profile        any          `json:"profile,omitempty"`
		Revision       int64        `json:"revision"`
		AuthorityEpoch int64        `json:"authority_epoch"`
		CreatedAt      time.Time    `json:"created_at"`
		UpdatedAt      time.Time    `json:"updated_at"`
		DismissedAt    *time.Time   `json:"dismissed_at,omitempty"`
	}{member.ID, member.Kind, member.DisplayName, member.Description, member.Membership, member.Status, member.DeliveryPaused, member.Reason, observed, lastOnline, control, profile, member.Revision, member.AuthorityEpoch, member.CreatedAt.UTC(), member.UpdatedAt.UTC(), dismissed})
}
func (member LiveMember) MarshalJSON() ([]byte, error) { return json.Marshal(member.Member) }

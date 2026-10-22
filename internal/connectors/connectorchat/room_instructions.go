package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
)

const MaxRoomInstructionTextBytes = 64 << 10

// RoomInstructions preserves the current six-field HTTP policy wire. Revision
// zero is an explicitly uninitialized room; nullable attribution stays nullable.
type RoomInstructions struct {
	RoomID         string     `json:"room_id"`
	Text           string     `json:"text"`
	Revision       int64      `json:"revision"`
	AuthorRole     *string    `json:"author_role"`
	AuthorMemberID *string    `json:"author_member_id"`
	UpdatedAt      *time.Time `json:"updated_at"`
}

func (value RoomInstructions) Validate() error {
	if identity.Validate(value.RoomID, "prj") != nil || value.Revision < 0 || !utf8.ValidString(value.Text) || len(value.Text) > MaxRoomInstructionTextBytes || value.Text != "" && strings.TrimSpace(value.Text) == "" {
		return errors.New("invalid Teamup room policy identity, revision or text")
	}
	if value.Revision == 0 {
		if value.Text != "" || value.AuthorRole != nil || value.AuthorMemberID != nil || value.UpdatedAt != nil {
			return errors.New("invalid uninitialized Teamup room policy")
		}
		return nil
	}
	if value.AuthorRole == nil || (*value.AuthorRole != "system" && *value.AuthorRole != "operator" && *value.AuthorRole != "agent") || value.UpdatedAt == nil || value.UpdatedAt.Before(time.Unix(0, 0)) {
		return errors.New("invalid Teamup room policy attribution")
	}
	_, offset := value.UpdatedAt.Zone()
	if *value.AuthorRole == "agent" && value.AuthorMemberID == nil {
		return errors.New("invalid Teamup room policy agent author")
	}
	if offset != 0 || value.AuthorMemberID != nil && (identity.Validate(*value.AuthorMemberID, "mem") != nil || *value.AuthorRole == "system") {
		return errors.New("invalid Teamup room policy author or timestamp")
	}
	return nil
}

// UnmarshalJSON requires the current wire while tolerating additive fields.
// Missing fields are never interpreted as an old-format empty policy.
func (value *RoomInstructions) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("invalid UTF-8 in Teamup room policy")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{"room_id", "text", "revision", "author_role", "author_member_id", "updated_at"} {
		if _, ok := fields[key]; !ok {
			return errors.New("incomplete Teamup room policy")
		}
	}
	for _, key := range []string{"room_id", "text", "revision"} {
		if bytes.Equal(bytes.TrimSpace(fields[key]), []byte("null")) {
			return errors.New("null Teamup room policy identity, text or revision")
		}
	}
	type wire RoomInstructions
	var decoded wire
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	result := RoomInstructions(decoded)
	if err := result.Validate(); err != nil {
		return err
	}
	*value = result
	return nil
}

func (value RoomInstructions) Clone() RoomInstructions {
	if value.AuthorRole != nil {
		role := *value.AuthorRole
		value.AuthorRole = &role
	}
	if value.AuthorMemberID != nil {
		member := *value.AuthorMemberID
		value.AuthorMemberID = &member
	}
	if value.UpdatedAt != nil {
		stamp := *value.UpdatedAt
		value.UpdatedAt = &stamp
	}
	return value
}

func (value RoomInstructions) Equal(other RoomInstructions) bool {
	if value.RoomID != other.RoomID || value.Text != other.Text || value.Revision != other.Revision || !equalPolicyString(value.AuthorRole, other.AuthorRole) || !equalPolicyString(value.AuthorMemberID, other.AuthorMemberID) {
		return false
	}
	if value.UpdatedAt == nil || other.UpdatedAt == nil {
		return value.UpdatedAt == nil && other.UpdatedAt == nil
	}
	return value.UpdatedAt.Equal(*other.UpdatedAt)
}

func equalPolicyString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// PresentedRoomInstructions is process-local selection metadata, not part of
// the six-field wire or a receipt. The adapter consumes it only after success.
type PresentedRoomInstructions struct {
	Instructions      RoomInstructions
	SessionGeneration uint64
	// SourceIdentity is optional adapter-local bookkeeping. A session counter
	// alone cannot distinguish replacement Room instances with equal counters.
	SourceIdentity any `json:"-"`
}

func (value *PresentedRoomInstructions) Clone() *PresentedRoomInstructions {
	if value == nil {
		return nil
	}
	return &PresentedRoomInstructions{Instructions: value.Instructions.Clone(), SessionGeneration: value.SessionGeneration, SourceIdentity: value.SourceIdentity}
}

package teamup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

var memberIDPattern = regexp.MustCompile(`^mem_[0-9a-hjkmnp-tv-z]{26}$`)

type BindingSubject struct {
	Namespace string `json:"namespace"`
	Value     string `json:"value"`
}

// BindingRegistration has exactly one wire mode. MemberID must be omitted for
// new and present (including explicit null) for confirm.
type BindingRegistration struct {
	Mode      string
	BindingID string
	Origin    string
	CommandID string
	Subject   *BindingSubject
	MemberID  *string
	// EffectAuthority is the command and effect epoch the core issued for the
	// spawn, enroll, acquire or recorded recovery that makes this call. It is
	// required in both modes; the core refuses a call without it.
	EffectAuthority EffectAuthority
	// These are local response guards, not extra wire fields. AllowLegacyAdoption
	// permits legacy-origin confirmations (both initial adoption and subsequent
	// confirms), only for a known pre-P1 binding. Once its epoch has been
	// recorded, it must be supplied on every subsequent confirmation.
	ExpectedOrigin      string
	ExpectedMemberEpoch *int64
	AllowLegacyAdoption bool
}

// BindingRegistrationResult is a snapshot, not a renewable effect capability.
// In particular, replaying new may return an incarnation dismissed since then.
type BindingRegistrationResult struct {
	BindingID   string  `json:"binding_id"`
	Origin      string  `json:"origin"`
	Linked      bool    `json:"linked"`
	MemberID    *string `json:"member_id"`
	MemberEpoch *int64  `json:"member_epoch"`
	Replayed    bool    `json:"replayed"`
}

func (request BindingRegistration) body() ([]byte, error) {
	if request.BindingID == "" || len(request.BindingID) > 256 || strings.TrimSpace(request.BindingID) != request.BindingID || strings.ContainsRune(request.BindingID, '\x00') {
		return nil, errors.New("invalid binding registration identity")
	}
	if !validEffectAuthority(request.EffectAuthority) {
		return nil, errors.New("binding registration requires a valid effect authority")
	}
	fields := map[string]any{"mode": request.Mode, "binding_id": request.BindingID, "effect_authority": request.EffectAuthority}
	switch request.Mode {
	case "new":
		if request.MemberID != nil || request.ExpectedOrigin != "" || request.ExpectedMemberEpoch != nil || request.AllowLegacyAdoption || !commandIDForRegistration.MatchString(request.CommandID) ||
			(request.Origin != "spawn" && request.Origin != "enroll") {
			return nil, errors.New("invalid new binding registration")
		}
		if (request.Origin == "enroll") != (request.Subject != nil) {
			return nil, errors.New("enroll registration requires a subject; spawn forbids it")
		}
		fields["origin"], fields["command_id"] = request.Origin, request.CommandID
		if request.Subject != nil {
			if request.Subject.Namespace == "" || len(request.Subject.Namespace) > 128 || request.Subject.Value == "" || len(request.Subject.Value) > 1024 ||
				strings.ContainsRune(request.Subject.Namespace+request.Subject.Value, '\x00') {
				return nil, errors.New("invalid enrollment subject")
			}
			fields["subject"] = request.Subject
		}
	case "confirm":
		if request.Origin != "" || request.CommandID != "" || request.Subject != nil ||
			(request.MemberID != nil && !memberIDPattern.MatchString(*request.MemberID)) ||
			(request.ExpectedOrigin != "spawn" && request.ExpectedOrigin != "enroll" && request.ExpectedOrigin != "legacy") ||
			(request.ExpectedOrigin == "legacy") != request.AllowLegacyAdoption ||
			(request.ExpectedMemberEpoch != nil && (request.MemberID == nil || *request.ExpectedMemberEpoch < 1)) ||
			(request.MemberID != nil && request.ExpectedMemberEpoch == nil && !request.AllowLegacyAdoption) {
			return nil, errors.New("invalid binding confirmation")
		}
		fields["member_id"] = request.MemberID // explicit null is required
	default:
		return nil, errors.New("unknown binding registration mode")
	}
	return json.Marshal(fields)
}

// validEffectAuthority accepts a dispatched command's identity or a recorded
// recovery creator's, with a positive epoch.
func validEffectAuthority(authority EffectAuthority) bool {
	return authority.Epoch >= 1 && authority.Epoch <= 9007199254740991 && authority.CommandID != "" && len(authority.CommandID) <= 256 &&
		commandIDForRegistration.MatchString(authority.CommandID)
}

var commandIDForRegistration = regexp.MustCompile(`^cmd_[A-Za-z0-9_-]{1,128}$`)

func (client *Client) RegisterBinding(ctx context.Context, request BindingRegistration) (BindingRegistrationResult, error) {
	body, err := request.body()
	if err != nil {
		return BindingRegistrationResult{}, err
	}
	// Pointer decoding distinguishes a missing required flag from false. The
	// original link snapshot can be unlinked, but cannot be malformed.
	var wire struct {
		BindingID   string          `json:"binding_id"`
		Origin      string          `json:"origin"`
		Linked      *bool           `json:"linked"`
		MemberID    json.RawMessage `json:"member_id"`
		MemberEpoch json.RawMessage `json:"member_epoch"`
		Replayed    *bool           `json:"replayed"`
	}
	if err := client.request(ctx, http.MethodPost, "/v1/managed/bindings:register", body, http.StatusOK, &wire); err != nil {
		return BindingRegistrationResult{}, err
	}
	if wire.BindingID != request.BindingID || wire.Linked == nil || wire.Replayed == nil ||
		len(wire.MemberID) == 0 || len(wire.MemberEpoch) == 0 ||
		(wire.Origin != "spawn" && wire.Origin != "enroll" && wire.Origin != "legacy") ||
		(request.Mode == "new" && wire.Origin != request.Origin) {
		return BindingRegistrationResult{}, errors.New("Teamup returned an invalid binding registration")
	}
	var memberID *string
	var memberEpoch *int64
	if json.Unmarshal(wire.MemberID, &memberID) != nil || json.Unmarshal(wire.MemberEpoch, &memberEpoch) != nil {
		return BindingRegistrationResult{}, errors.New("Teamup returned an invalid binding incarnation")
	}
	if *wire.Linked {
		if request.Mode == "new" && request.Origin == "spawn" {
			return BindingRegistrationResult{}, errors.New("Teamup linked a new spawn registration")
		}
		if memberID == nil || !memberIDPattern.MatchString(*memberID) || memberEpoch == nil || *memberEpoch < 1 {
			return BindingRegistrationResult{}, errors.New("Teamup returned an invalid linked incarnation")
		}
	} else if memberID != nil || memberEpoch != nil {
		return BindingRegistrationResult{}, errors.New("Teamup returned an invalid unlinked registration")
	}
	if request.Mode == "confirm" {
		if wire.Origin != request.ExpectedOrigin || (wire.Origin == "legacy" && !request.AllowLegacyAdoption) || !sameOptionalString(request.MemberID, memberID) ||
			(!(request.AllowLegacyAdoption && request.MemberID != nil && request.ExpectedMemberEpoch == nil) && !sameOptionalEpoch(request.ExpectedMemberEpoch, memberEpoch)) {
			return BindingRegistrationResult{}, errors.New("Teamup confirmed a different binding incarnation")
		}
	}
	return BindingRegistrationResult{BindingID: wire.BindingID, Origin: wire.Origin, Linked: *wire.Linked,
		MemberID: memberID, MemberEpoch: memberEpoch, Replayed: *wire.Replayed}, nil
}

func sameOptionalString(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func sameOptionalEpoch(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

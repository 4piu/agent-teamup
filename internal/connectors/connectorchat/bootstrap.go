package connectorchat

import (
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/settings"
)

type Profile struct {
	AdapterID        string
	AdapterVersion   string
	SubjectNamespace string
	DisplayPrefix    string
	// DisplayName overrides the default prefix plus native-ID prefix for
	// adapters whose existing presentation contract hides native identity.
	// It never selects or changes the subject.
	DisplayName string
	Description string
}

type BootstrapResponse struct {
	RoomInstructions *RoomInstructions `json:"room_instructions"`
	SessionHandle    string            `json:"session_handle"`
	ConnectionID     string            `json:"connection_id"`
	// ConnectorProtocol is the room's protocol. A room that predates the field
	// omits it, which means protocol 1; read it with connectorprotocol.RoomProtocol.
	ConnectorProtocol *int `json:"connector_protocol"`
	Session           struct {
		ID string `json:"id"`
	} `json:"session"`
	Member struct {
		ID             string `json:"id"`
		AuthorityEpoch int64  `json:"authority_epoch"`
		// ConnectorBuildState is the server's reading of this connector's
		// reported build: same, different or unknown (also absent).
		ConnectorBuildState string `json:"connector_build_state"`
	} `json:"member"`
	ChannelIDs   []string          `json:"channel_ids"`
	Instructions []Instruction     `json:"instructions"`
	Settings     settings.Snapshot `json:"settings"`
}

type ContextSnapshot struct {
	RoomInstructions *RoomInstructions `json:"room_instructions"`
	Members          []Member          `json:"members"`
	Channels         []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"channels"`
	ThroughSequence int64 `json:"through_sequence"`
	Cohorts         []struct {
		ChannelID string   `json:"channel_id"`
		MemberIDs []string `json:"member_ids"`
	} `json:"cohorts"`
	Instructions []Instruction `json:"instructions"`
	// Settings is the room's serving settings. It is absent from a snapshot
	// written before the room served settings through its snapshot.
	Settings *settings.Snapshot `json:"settings,omitempty"`
}

func BootstrapBody(profile Profile, subject string) ([]byte, error) {
	return BootstrapBodyWithManagedContext(profile, subject, nil)
}

func BootstrapBodyWithManagedContext(profile Profile, subject string, managed *ManagedContext) ([]byte, error) {
	return BootstrapBodyWithAuthority(profile, subject, managed, nil)
}

// BootstrapBodyWithAuthority keeps managed ownership separate from a BYOC
// membership pin. A pin validates an exact incarnation; it never enrolls one.
func BootstrapBodyWithAuthority(profile Profile, subject string, managed *ManagedContext, pin *PinnedMember) ([]byte, error) {
	if managed != nil && pin != nil {
		return nil, errors.New("managed ownership and a pinned BYOC membership are exclusive")
	}
	if pin != nil {
		if err := pin.Validate(); err != nil {
			return nil, err
		}
	}
	if profile.AdapterID == "" || profile.AdapterVersion == "" || profile.SubjectNamespace == "" || profile.DisplayPrefix == "" || profile.Description == "" || len(subject) < 8 {
		return nil, errors.New("complete connector profile and native subject are required")
	}
	displayName := profile.DisplayName
	if displayName == "" {
		displayName = profile.DisplayPrefix + " " + subject[:8]
	}
	body := map[string]any{
		"connector_protocol": connectorprotocol.Current(),
		"adapter_id":         profile.AdapterID, "adapter_version": profile.AdapterVersion,
		"subject_namespace": profile.SubjectNamespace, "subject_value": subject,
		"display_name": displayName,
		"description":  profile.Description,
	}
	if managed != nil {
		if err := managed.Validate(profile.SubjectNamespace, subject); err != nil {
			return nil, err
		}
		owner := map[string]any{"binding_id": managed.Owner.BindingID, "acquisition_id": managed.Owner.AcquisitionID, "revision": managed.Owner.Revision}
		if managed.Owner.EffectAuthority.CommandID != "" && managed.Owner.EffectAuthority.Epoch > 0 {
			owner["effect_authority"] = managed.Owner.EffectAuthority
		}
		body["managed_owner"] = owner
	}
	if pin != nil {
		body["pinned_member"] = *pin
	}
	return json.Marshal(body)
}

func AssignedContext(snapshot ContextSnapshot, memberID string) ([]string, []Instruction) {
	assigned := make(map[string]bool)
	channels := make([]string, 0)
	for _, cohort := range snapshot.Cohorts {
		for _, candidate := range cohort.MemberIDs {
			if candidate == memberID {
				assigned[cohort.ChannelID] = true
				channels = append(channels, cohort.ChannelID)
				break
			}
		}
	}
	instructions := make([]Instruction, 0, len(channels))
	for _, instruction := range snapshot.Instructions {
		if assigned[instruction.ChannelID] {
			instructions = append(instructions, instruction)
		}
	}
	return channels, instructions
}

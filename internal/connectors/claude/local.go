package claude

import (
	"context"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const QueueSuccessBoundary = "Claude emitted the exact queued lifecycle receipt for one caller-identified message on the bound native session; model completion is not implied."

const CompatibilitySuccessBoundary = "After Claude reported the bound native session idle, its UserPromptSubmit hook observed the exact once-submitted Teamup delivery envelope on the bound tmux pane; model completion is not implied."

const SessionMessageSuccessBoundary = "Claude's bound per-session inbox accepted the once-written Teamup envelope and its root UserPromptSubmit hook observed the exact native-session prompt; model completion is not implied."

const (
	ManagedAdapterID      = "claude-stream-json"
	ManagedAdapterVersion = AdapterVersion
)

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{
		AdapterID: ManagedAdapterID, AdapterVersion: ManagedAdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Claude", Description: "Claude managed conversation",
	}
}

// NewManagedLocalRoom creates the project-local Teamup session used only by a
// manager-owned Claude connector with a live private delivery driver.
func NewManagedLocalRoom(parent context.Context, subject string) (Room, error) {
	return localroom.New(parent, localroom.Options{
		Profile: managedBootstrapProfile(),
		Subject: subject,
		Methods: []localroom.MethodAdvertisement{{
			MethodID: QueueMethodID, ContractVersion: 1, DisplayLabel: "Queue message",
			MaximumArgumentsBytes: 2,
			ArgumentsSchema:       map[string]any{"type": "object", "additionalProperties": false},
			ResultSchema: map[string]any{
				"type": "object", "required": []string{"queued_command_uuid", "native_session_id"},
				"properties": map[string]any{
					"queued_command_uuid": map[string]any{"type": "string", "format": "uuid"},
					"native_session_id":   map[string]any{"type": "string", "format": "uuid"},
				},
				"additionalProperties": false,
			},
			SuccessBoundary: QueueSuccessBoundary,
		}},
		AvailabilityState: "available",
		WorkState:         "unknown",
	})
}

// NewBYOCLocalRoom creates a pull-only project room session for a
// user-controlled Claude conversation. No inbound delivery method is
// advertised because Claude Code exposes no definite external prompt receipt
// for an arbitrary attached conversation.
func NewBYOCLocalRoom(parent context.Context, subject, expectedRoomID string) (Room, error) {
	return newBYOCLocalRoom(parent, subject, expectedRoomID, nil)
}

// NewBYOCCompatibilityLocalRoom creates the opt-in tmux-backed BYOC profile.
// The separate method name prevents callers from mistaking terminal submission
// plus hook correlation for Claude's stronger managed native queue receipt.
func NewBYOCCompatibilityLocalRoom(parent context.Context, subject, expectedRoomID string) (Room, error) {
	return newBYOCLocalRoom(parent, subject, expectedRoomID, []localroom.MethodAdvertisement{{
		MethodID: CompatibilityMethodID, ContractVersion: 1, DisplayLabel: "Compatibility submit when idle",
		MaximumArgumentsBytes: 2,
		ArgumentsSchema:       map[string]any{"type": "object", "additionalProperties": false},
		ResultSchema: map[string]any{
			"type": "object", "required": []string{"observed_delivery_id", "native_session_id"},
			"properties": map[string]any{
				"observed_delivery_id": map[string]any{"type": "string"},
				"native_session_id":    map[string]any{"type": "string", "format": "uuid"},
			},
			"additionalProperties": false,
		},
		SuccessBoundary: CompatibilitySuccessBoundary,
	}})
}

// NewBYOCSessionMessageLocalRoom creates the native per-session inbox profile.
// Claude decides whether an accepted message begins an idle turn or enters at
// the next active-turn tool boundary; Teamup reports only the exact hook receipt.
func NewBYOCSessionMessageLocalRoom(parent context.Context, subject, expectedRoomID string) (Room, error) {
	return newBYOCLocalRoom(parent, subject, expectedRoomID, []localroom.MethodAdvertisement{{
		MethodID: SessionMessageMethodID, ContractVersion: 1, DisplayLabel: "Native session message",
		MaximumArgumentsBytes: 2,
		ArgumentsSchema:       map[string]any{"type": "object", "additionalProperties": false},
		ResultSchema: map[string]any{
			"type": "object", "required": []string{"observed_delivery_id", "native_session_id"},
			"properties": map[string]any{
				"observed_delivery_id": map[string]any{"type": "string"},
				"native_session_id":    map[string]any{"type": "string", "format": "uuid"},
			},
			"additionalProperties": false,
		},
		SuccessBoundary: SessionMessageSuccessBoundary,
	}})
}

func newBYOCLocalRoom(parent context.Context, subject, expectedRoomID string, methods []localroom.MethodAdvertisement) (Room, error) {
	if methods == nil {
		methods = []localroom.MethodAdvertisement{}
	}
	return localroom.New(parent, localroom.Options{
		Profile: connectorchat.Profile{
			AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
			DisplayPrefix: "Claude", Description: "Claude BYOC conversation",
		},
		Subject: subject, ExpectedRoomID: expectedRoomID, Methods: methods,
		AvailabilityState: "available", WorkState: "unknown",
	})
}

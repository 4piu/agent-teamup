package claude

import (
	"context"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const QueueSuccessBoundary = "Claude emitted the exact queued lifecycle receipt for one caller-identified message on the bound native session; model completion is not implied."

// NewManagedLocalRoom creates the project-local Teamup session used only by a
// manager-owned Claude connector with a live private delivery driver.
func NewManagedLocalRoom(parent context.Context, subject string) (Room, error) {
	return localroom.New(parent, localroom.Options{
		Profile: connectorchat.Profile{
			AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
			DisplayPrefix: "Claude", Description: "Claude managed conversation",
		},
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
func NewBYOCLocalRoom(parent context.Context, subject string) (Room, error) {
	return localroom.New(parent, localroom.Options{
		Profile: connectorchat.Profile{
			AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
			DisplayPrefix: "Claude", Description: "Claude BYOC conversation",
		},
		Subject: subject, Methods: []localroom.MethodAdvertisement{},
		AvailabilityState: "available", WorkState: "unknown",
	})
}

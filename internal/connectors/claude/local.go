package claude

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const QueueSuccessBoundary = "Claude emitted the exact queued lifecycle receipt for one caller-identified input on the bound native session; model completion is not implied."
const CompatibilitySuccessBoundary = "After Claude reported the native session idle, its UserPromptSubmit hook observed the complete once-submitted Teamup input on the bound tmux pane; model completion is not implied."
const SessionMessageSuccessBoundary = "Claude's bound per-session inbox accepted the once-written Teamup input and its root UserPromptSubmit hook observed the exact native-session prompt; model completion is not implied."
const (
	ManagedAdapterID      = "claude-stream-json"
	ManagedAdapterVersion = AdapterVersion
)

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: ManagedAdapterID, AdapterVersion: ManagedAdapterVersion, SubjectNamespace: SubjectNamespace, DisplayPrefix: "Claude", Description: "Claude managed conversation"}
}
func NewManagedLocalRoom(parent context.Context, subject string, managed connectorchat.ManagedContext) (Room, error) {
	// A managed worker's startup attachment is not a use.
	return localroom.New(parent, localroom.Options{Profile: managedBootstrapProfile(), Subject: subject, ManagedContext: &managed,
		NativeSupport: connectorchat.NativeSupport{Queue: true}, PassiveStartup: true})
}

// NewBYOCLocalRoom retains addressed messages without claiming native input.
func NewBYOCLocalRoom(parent context.Context, subject, expectedRoomID string) (Room, error) {
	return newBYOCLocalRoom(parent, subject, expectedRoomID, connectorchat.NativeSupport{})
}
func NewBYOCCompatibilityLocalRoom(parent context.Context, subject, expectedRoomID string) (Room, error) {
	return newBYOCLocalRoom(parent, subject, expectedRoomID, connectorchat.NativeSupport{Start: true})
}
func NewBYOCSessionMessageLocalRoom(parent context.Context, subject, expectedRoomID string) (Room, error) {
	return newBYOCLocalRoom(parent, subject, expectedRoomID, connectorchat.NativeSupport{Queue: true})
}
func byocProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace, DisplayPrefix: "Claude", Description: "Claude BYOC conversation"}
}

func newBYOCLocalRoom(parent context.Context, subject, expectedRoomID string, support connectorchat.NativeSupport) (Room, error) {
	return localroom.New(parent, localroom.Options{Profile: byocProfile(), Subject: subject, ExpectedRoomID: expectedRoomID, NativeSupport: support})
}

// EnrollBYOC performs one explicit join of a Claude conversation.
func EnrollBYOC(ctx context.Context, subject, expectedRoomID, key string) (localroom.JoinResult, error) {
	return localroom.Enroll(ctx, localroom.Options{Profile: byocProfile(), Subject: subject, ExpectedRoomID: expectedRoomID}, key)
}

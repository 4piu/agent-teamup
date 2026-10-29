package claude

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// Wake boundaries: each route hands Claude a one-line, content-free unread
// summary. No receipt is awaited; the agent reads its mailbox itself.
const QueueSuccessBoundary = "wakes idle: the managed controller queues the wake-up line as a user turn in the bound conversation."
const CompatibilitySuccessBoundary = "wakes idle: the wake-up line is typed into the bound tmux pane only after Claude reports the session idle."
const SessionMessageSuccessBoundary = "wakes idle: the wake-up line is written to Claude's per-session inbox; Claude takes it at its next boundary."
const (
	ManagedAdapterID      = "claude-stream-json"
	ManagedAdapterVersion = AdapterVersion
)

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: ManagedAdapterID, AdapterVersion: ManagedAdapterVersion, SubjectNamespace: SubjectNamespace, DisplayPrefix: "Claude", Description: "Claude managed conversation"}
}
func NewManagedLocalRoom(parent context.Context, subject string, managed connectorchat.ManagedContext) (Room, error) {
	// The connection actor owns initial on-demand startup and cancellation.
	room, err := localroom.New(connectorchat.Passive(parent), localroom.Options{Profile: managedBootstrapProfile(), Subject: subject, ManagedContext: &managed,
		NativeSupport: connectorchat.NativeSupport{Queue: true}})
	if err != nil {
		return nil, err
	}
	return room, nil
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
	room, err := localroom.New(parent, localroom.Options{Profile: byocProfile(), Subject: subject, ExpectedRoomID: expectedRoomID, NativeSupport: support})
	if err != nil {
		return nil, err
	}
	return room, nil
}

// EnrollBYOC performs one explicit join of a Claude conversation.
func EnrollBYOC(ctx context.Context, subject, expectedRoomID, key string) (localroom.JoinResult, error) {
	return localroom.Enroll(ctx, localroom.Options{Profile: byocProfile(), Subject: subject, ExpectedRoomID: expectedRoomID}, key)
}

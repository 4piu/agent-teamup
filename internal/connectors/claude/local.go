package claude

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"time"
)

const (
	ManagedAdapterID      = "claude-stream-json"
	ManagedAdapterVersion = AdapterVersion
)

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: ManagedAdapterID, AdapterVersion: ManagedAdapterVersion, SubjectNamespace: managedSubjectNamespace, DisplayPrefix: "Claude", Description: "Claude managed conversation"}
}
func NewManagedLocalRoom(parent context.Context, subject, member string, link *managedLink) (Room, error) {
	options := localroom.Options{Profile: managedBootstrapProfile(), Subject: subject, ManagedMemberID: member,
		NativeSupport: connectorchat.NativeSupport{Queue: true}}
	if link != nil {
		options.OnAttached = func(ctx context.Context) { _ = link.joined(ctx) }
		options.OnConnection = func(ctx context.Context, connected bool) {
			send, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_ = link.connection(send, connected)
		}
	}
	room, err := localroom.New(connectorchat.Passive(parent), options)
	if err != nil {
		return nil, err
	}
	return room, nil
}

// NewBYOCLocalRoom retains addressed messages without claiming native input.
func NewBYOCLocalRoom(parent context.Context, subject, expectedRoomID string) (Room, error) {
	return newBYOCLocalRoom(parent, subject, expectedRoomID, connectorchat.NativeSupport{})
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

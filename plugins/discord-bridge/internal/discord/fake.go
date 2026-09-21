package discord

import (
	"context"
	"errors"
	"sync"
)

// Fake is a deterministic, in-memory Adapter used by module and composed
// tests. It performs no network or listener operation.
type Fake struct {
	mu          sync.Mutex
	IdentityDoc Identity
	OpenError   error
	IdentityErr error
	RunError    error
	events      []Event
	opens       []OpenRequest
	closed      int
}

func (fake *Fake) Queue(events ...Event) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.events = append(fake.events, events...)
}

func (fake *Fake) Open(_ context.Context, request OpenRequest) (Session, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.opens = append(fake.opens, request)
	if fake.OpenError != nil {
		return nil, fake.OpenError
	}
	return &fakeSession{owner: fake}, nil
}

func (fake *Fake) OpenRequests() []OpenRequest {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]OpenRequest(nil), fake.opens...)
}

func (fake *Fake) CloseCount() int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.closed
}

type fakeSession struct{ owner *Fake }

func (session *fakeSession) Identity(context.Context) (Identity, error) {
	session.owner.mu.Lock()
	defer session.owner.mu.Unlock()
	return session.owner.IdentityDoc, session.owner.IdentityErr
}

func (session *fakeSession) Run(ctx context.Context, readiness func(bool), handler EventHandler) error {
	if readiness == nil || handler == nil {
		return errors.New("Discord ready and event handlers are required")
	}
	readiness(true)
	session.owner.mu.Lock()
	events := append([]Event(nil), session.owner.events...)
	runError := session.owner.RunError
	session.owner.mu.Unlock()
	for _, event := range events {
		if err := handler(ctx, event); err != nil {
			return err
		}
	}
	if runError != nil {
		return runError
	}
	<-ctx.Done()
	return ctx.Err()
}

func (session *fakeSession) DeferInteraction(context.Context, InteractionRef) error { return nil }

func (session *fakeSession) RespondInteraction(context.Context, InteractionRef, string) error {
	return nil
}

func (session *fakeSession) CompleteDeferredInteraction(context.Context, InteractionRef, string) (string, error) {
	return "1", nil
}

func (session *fakeSession) SendChannelMessage(context.Context, OutboundMessage) (string, error) {
	return "1", nil
}

func (session *fakeSession) Close() error {
	session.owner.mu.Lock()
	defer session.owner.mu.Unlock()
	session.owner.closed++
	return nil
}

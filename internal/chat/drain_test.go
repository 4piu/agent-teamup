package chat

import (
	"errors"
	"testing"
	"time"
)

func TestDrainGatesOrdinaryMutationsWithoutRenewalOrRateChargeAndAllowsAcknowledge(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
		CreateActorBurst: 3, CreateActorPerMinute: 3, CreateProjectBurst: 3, CreateProjectPerMinute: 3,
	}})
	agent := mustAttachAgent(t, room, "drain-gate")
	sent := simplifiedSend(t, room, agent.Member.ID, "drain-gate-unread", "normal", "")
	before, err := room.repo.LookupSession(room.ctx, agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	beforeMessages := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages")
	if !room.repo.BeginDrain() || room.repo.BeginDrain() || !room.repo.IsDraining() {
		t.Fatal("BeginDrain was not idempotent")
	}
	if _, err := room.repo.Heartbeat(room.ctx, agent.Issued.Handle); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("heartbeat during drain = %v", err)
	}
	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("close during drain = %v", err)
	}
	if _, err := room.repo.IssueOperatorSession(room.ctx, false); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("operator issue during drain = %v", err)
	}
	after, err := room.repo.LookupSession(room.ctx, agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ExpiresAt.Equal(before.ExpiresAt) || !after.LastRenewedAt.Equal(before.LastRenewedAt) {
		t.Fatalf("drain heartbeat renewed session: before=%#v after=%#v", before, after)
	}
	rateScope := createRateScope(room.actor.Role, room.actor.MemberID)
	rateBefore := room.repo.rates.createActors[rateScope]
	request := basicMessageRequest(room, "drain-rejected-message", []string{room.boot.Human.ID})
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("message during drain = %v", err)
	}
	if got := room.repo.rates.createActors[rateScope]; got != rateBefore {
		t.Fatalf("rejected message changed create-rate bucket: before=%#v after=%#v", rateBefore, got)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages"); got != beforeMessages {
		t.Fatalf("rejected message count = %d, want %d", got, beforeMessages)
	}

	// Acknowledgment is a drain finalizer: content already read can still
	// be acknowledged while the server drains (M1 wire §10).
	items, err := room.repo.AcknowledgeInbox(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID, []string{sent.Message.ID})
	if err != nil || len(items) != 1 || items[0].State != EntryAcknowledged {
		t.Fatalf("acknowledge during drain = %#v, %v", items, err)
	}
	if err := room.repo.ShutdownSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	if state := entryState(t, room, sent.Message.ID, agent.Member.ID); state != EntryAcknowledged {
		t.Fatalf("shutdown changed the acknowledgment: %s", state)
	}
}

func TestDrainWaitsForMutationAlreadyInsideRepositorySerialization(t *testing.T) {
	room := newRoomFixture(t)
	beforeMessages := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages")
	blocker, err := room.store.BeginWrite(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "pre-gate-in-flight", []string{room.boot.Human.ID})
	mutation := make(chan error, 1)
	go func() {
		_, sendErr := room.repo.SendMessage(room.ctx, room.actor, request)
		mutation <- sendErr
	}()

	// The sender acquires Repository.mu before waiting for SQLite's writer. Once
	// observed, BeginDrain must queue behind it rather than reject it post hoc.
	deadline := time.Now().Add(time.Second)
	for room.repo.mu.TryLock() {
		room.repo.mu.Unlock()
		if time.Now().After(deadline) {
			_ = blocker.Rollback()
			t.Fatal("mutation did not enter repository serialization")
		}
		time.Sleep(time.Millisecond)
	}
	drained := make(chan bool, 1)
	go func() { drained <- room.repo.BeginDrain() }()
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-mutation; err != nil {
		t.Fatalf("pre-gate mutation = %v", err)
	}
	if !<-drained {
		t.Fatal("drain did not become active")
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages"); got != beforeMessages+1 {
		t.Fatalf("pre-gate message count = %d, want %d", got, beforeMessages+1)
	}
}

func TestDrainIntentRejectsMutationOnlyQueuedForRepositorySerialization(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "queued-before-drain", []string{room.boot.Human.ID})
	room.repo.mu.Lock()
	mutation := make(chan error, 1)
	go func() {
		_, err := room.repo.SendMessage(room.ctx, room.actor, request)
		mutation <- err
	}()
	drained := make(chan bool, 1)
	go func() { drained <- room.repo.BeginDrain() }()
	deadline := time.Now().Add(time.Second)
	for !room.repo.drainRequested.Load() {
		if time.Now().After(deadline) {
			room.repo.mu.Unlock()
			t.Fatal("drain intent was not published")
		}
		time.Sleep(time.Millisecond)
	}
	room.repo.mu.Unlock()
	if err := <-mutation; !errors.Is(err, ErrServerStopping) {
		t.Fatalf("queued mutation = %v", err)
	}
	if !<-drained {
		t.Fatal("drain did not become active")
	}
}

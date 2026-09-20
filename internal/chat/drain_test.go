package chat

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestDrainGatesOrdinaryMutationsWithoutRenewalOrRateChargeAndAllowsFinish(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
		CreateActorBurst: 3, CreateActorPerMinute: 3, CreateProjectBurst: 3, CreateProjectPerMinute: 3,
		CommandAgentBurst: 2, CommandAgentPerMinute: 2, CommandProjectBurst: 2, CommandProjectPerMinute: 2,
	}})
	fixture := newPendingDeliveryFixture(t, room, "drain-gate", nil)
	queued := sendPendingToAttachedAgent(t, room, fixture.agent, "drain-gate-queued")
	started, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
	if err != nil || started.Delivery.State != DeliveryExecuting {
		t.Fatalf("start = %#v, %v", started, err)
	}
	before, err := room.repo.LookupSession(room.ctx, fixture.agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	beforeMessages := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages")
	beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if !room.repo.BeginDrain() || room.repo.BeginDrain() || !room.repo.IsDraining() {
		t.Fatal("BeginDrain was not idempotent")
	}
	if _, err := room.repo.Heartbeat(room.ctx, fixture.agent.Issued.Handle); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("heartbeat during drain = %v", err)
	}
	if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("close during drain = %v", err)
	}
	if _, err := room.repo.IssueOperatorSession(room.ctx, false); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("operator issue during drain = %v", err)
	}
	after, err := room.repo.LookupSession(room.ctx, fixture.agent.Issued.Handle)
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
	commandBefore := room.repo.rates.commandAgents[fixture.agent.Member.ID]
	if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		queued.ID, StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("start during drain = %v", err)
	}
	if got := room.repo.rates.commandAgents[fixture.agent.Member.ID]; got != commandBefore {
		t.Fatalf("rejected start changed command-rate bucket: before=%#v after=%#v", commandBefore, got)
	}
	queuedAfter, err := room.repo.GetDelivery(room.ctx, queued.ID)
	if err != nil || queuedAfter.State != DeliveryPending || queuedAfter.Revision != 1 {
		t.Fatalf("rejected start changed delivery = %#v, %v", queuedAfter, err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages"); got != beforeMessages {
		t.Fatalf("rejected message count = %d, want %d", got, beforeMessages)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeEvents {
		t.Fatalf("rejected mutation event count = %d, want %d", got, beforeEvents)
	}

	waitResult := make(chan error, 1)
	waitContext, cancelWait := context.WithTimeout(room.ctx, time.Second)
	defer cancelWait()
	go func() { waitResult <- room.repo.WaitForNoExecuting(waitContext) }()
	finish := FinishDeliveryRequest{ExpectedRevision: 2, Outcome: DeliverySucceeded,
		Code: "done", Summary: "The effect completed during server drain."}
	finished, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle, fixture.delivery.ID, finish)
	if err != nil || finished.Delivery.State != DeliverySucceeded {
		t.Fatalf("finish during drain = %#v, %v", finished, err)
	}
	if err := <-waitResult; err != nil {
		t.Fatalf("wait for executing = %v", err)
	}
	if err := room.repo.ShutdownSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	stable, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
	if err != nil || stable.State != DeliverySucceeded || stable.TerminalCode != "done" {
		t.Fatalf("shutdown changed winning finish = %#v, %v", stable, err)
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

func TestFinishAndDrainDeadlineHaveOneDurableWinner(t *testing.T) {
	for attempt := 0; attempt < 20; attempt++ {
		room := newRoomFixture(t)
		fixture := newPendingDeliveryFixture(t, room, "drain-race", nil)
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatal(err)
		}
		room.repo.BeginDrain()
		start := make(chan struct{})
		var wait sync.WaitGroup
		wait.Add(2)
		go func() {
			defer wait.Done()
			<-start
			_, _ = room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle, fixture.delivery.ID,
				FinishDeliveryRequest{ExpectedRevision: 2, Outcome: DeliverySucceeded,
					Code: "done", Summary: "The effect boundary completed."})
		}()
		go func() {
			defer wait.Done()
			<-start
			_ = room.repo.ShutdownSessions(room.ctx)
		}()
		close(start)
		wait.Wait()
		delivery, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
		if err != nil {
			t.Fatal(err)
		}
		if delivery.Revision != 3 || delivery.State != DeliverySucceeded && delivery.State != DeliveryOutcomeUnknown {
			t.Fatalf("race result = %#v", delivery)
		}
		assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE affected_entity_id = ? AND event_type IN ('delivery.succeeded','delivery.outcome_unknown')`, 1, delivery.ID)
	}
}

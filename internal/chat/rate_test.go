package chat

import (
	"errors"
	"testing"
	"time"
)

func TestCreateRateActorProjectSharingRefillReplayAndInvalidExemption(t *testing.T) {
	t.Run("operator messages and redelivery share actor", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CreateActorBurst: 2, CreateActorPerMinute: 1,
			CreateProjectBurst: 20, CreateProjectPerMinute: 20,
		}})
		fixture := newFailedDeliveryFixture(t, room, "rate-shared-redelivery")
		redelivery, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "rate-redelivery"))
		if err != nil {
			t.Fatal(err)
		}
		beforeMessages := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages")
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "rate-third", []string{room.boot.Human.ID})); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("shared actor limit = %v", err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", beforeMessages)
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", beforeEvents)

		// Durable replay precedes rate charging and availability/latest drift.
		replay, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "rate-redelivery"))
		if err != nil || !replay.Replayed || replay.Delivery.ID != redelivery.Delivery.ID {
			t.Fatalf("rate-exempt replay = %#v, %v", replay, err)
		}

		room.clock.Advance(time.Minute)
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "rate-after-refill", []string{room.boot.Human.ID})); err != nil {
			t.Fatalf("refilled create bucket = %v", err)
		}
	})

	t.Run("invalid request does not charge", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CreateActorBurst: 1, CreateActorPerMinute: 1,
			CreateProjectBurst: 10, CreateProjectPerMinute: 10,
		}})
		invalid := basicMessageRequest(room, "invalid-rate", []string{room.boot.Human.ID})
		invalid.Priority = "impossible"
		if _, err := room.repo.SendMessage(room.ctx, room.actor, invalid); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("invalid request = %v", err)
		}
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "valid-after-invalid", []string{room.boot.Human.ID})); err != nil {
			t.Fatalf("invalid request consumed rate = %v", err)
		}
	})

	t.Run("project scope across actors", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CreateActorBurst: 10, CreateActorPerMinute: 10,
			CreateProjectBurst: 2, CreateProjectPerMinute: 1,
		}})
		first := mustAttachAgent(t, room, "rate-project-first")
		second := mustAttachAgent(t, room, "rate-project-second")
		third := mustAttachAgent(t, room, "rate-project-third")
		for index, agent := range []AgentAttachment{first, second} {
			request := basicMessageRequest(room, "project-rate-"+string(rune('a'+index)), []string{room.boot.Human.ID})
			if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), request); err != nil {
				t.Fatal(err)
			}
		}
		before := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages")
		_, err := room.repo.SendMessage(room.ctx, ActorFromSession(third.Issued.Session),
			basicMessageRequest(room, "project-rate-c", []string{room.boot.Human.ID}))
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("project create limit = %v", err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", before)
		var detail *RateLimitError
		if !errors.As(err, &detail) || detail.Scope != "project" || detail.RetryAfter <= 0 {
			t.Fatalf("rate detail = %#v", detail)
		}
	})

	t.Run("paired buckets charge atomically", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CreateActorBurst: 1, CreateActorPerMinute: 1,
			CreateProjectBurst: 2, CreateProjectPerMinute: 1,
		}})
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "paired-operator-first", []string{room.boot.Human.ID})); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "paired-operator-rejected", []string{room.boot.Human.ID})); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("actor rejection = %v", err)
		}
		firstAgent := mustAttachAgent(t, room, "paired-agent-first")
		if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(firstAgent.Issued.Session),
			basicMessageRequest(room, "paired-agent-accepted", []string{room.boot.Human.ID})); err != nil {
			t.Fatalf("actor rejection consumed project token: %v", err)
		}
		secondAgent := mustAttachAgent(t, room, "paired-agent-second")
		if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(secondAgent.Issued.Session),
			basicMessageRequest(room, "paired-project-rejected", []string{room.boot.Human.ID})); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("project bucket was not exhausted = %v", err)
		}
	})
}

func TestDeliveryInputCommandRateAgentProjectReplayAndValidation(t *testing.T) {
	t.Run("agent scope start finish and replay", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{CommandAgentBurst: 2, CommandAgentPerMinute: 1, CommandProjectBurst: 20, CommandProjectPerMinute: 20}})
		fixture := newPendingDeliveryFixture(t, room, "command-rate", nil)
		input := simplifiedStart(t, room, fixture.agent, "command-input", "live", fixture.delivery.ID)
		proof := FinishDeliveryInputRequest{ExpectedRevision: input.Revision, Outcome: "succeeded", Boundary: "accepted"}
		finished, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), input.ID, proof)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), input.ID, proof)
		if err != nil || !replay.Replayed || replay.Input.ID != finished.Input.ID {
			t.Fatalf("finish replay=%#v err=%v", replay, err)
		}
		request := StartDeliveryInputRequest{IdempotencyKey: "command-input", Kind: "live", DeliveryID: fixture.delivery.ID, ExpectedRevision: 1}
		startedReplay, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), request)
		if err != nil || !startedReplay.Replayed || startedReplay.Input == nil || startedReplay.Input.ID != input.ID {
			t.Fatalf("start replay=%#v err=%v", startedReplay, err)
		}
		next := mustSend(t, room, basicMessageRequest(room, "command-rate-next", []string{fixture.agent.Member.ID}))
		before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		request.IdempotencyKey, request.DeliveryID = "next-input", *next.RecipientResults[0].DeliveryID
		if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), request); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("start and finish did not exhaust command burst: %v", err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", before)
	})
	t.Run("invalid revision does not charge", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{CommandAgentBurst: 1, CommandAgentPerMinute: 1, CommandProjectBurst: 10, CommandProjectPerMinute: 10}})
		fixture := newPendingDeliveryFixture(t, room, "invalid-rate", nil)
		actor := ActorFromSession(fixture.agent.Issued.Session)
		bad := StartDeliveryInputRequest{IdempotencyKey: "bad-revision", Kind: "live", DeliveryID: fixture.delivery.ID, ExpectedRevision: 2}
		if _, err := room.repo.StartDeliveryInput(room.ctx, actor, bad); !errors.Is(err, ErrStaleRevision) {
			t.Fatalf("invalid revision=%v", err)
		}
		simplifiedStart(t, room, fixture.agent, "valid-revision", "live", fixture.delivery.ID)
	})
	t.Run("not ready does not charge or terminalize", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{CommandAgentBurst: 1, CommandAgentPerMinute: 1, CommandProjectBurst: 10, CommandProjectPerMinute: 10}})
		fixture := newPendingDeliveryFixture(t, room, "not-ready-rate", nil)
		simplifiedStatus(t, room, fixture.agent, "unknown", NativeSupport{})
		before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		request := StartDeliveryInputRequest{IdempotencyKey: "not-ready-input", Kind: "live", DeliveryID: fixture.delivery.ID, ExpectedRevision: 1}
		if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), request); !errors.Is(err, ErrInputNotReady) {
			t.Fatalf("not ready=%v", err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", before)
		unchanged, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
		if err != nil || unchanged.State != DeliveryPending || unchanged.Revision != 1 {
			t.Fatalf("not ready mutated=%#v err=%v", unchanged, err)
		}
		mustPublishReadyAgent(t, room, fixture.agent)
		simplifiedStart(t, room, fixture.agent, "ready-input", "live", fixture.delivery.ID)
	})
	t.Run("stable member across reconnect", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{CommandAgentBurst: 1, CommandAgentPerMinute: 1, CommandProjectBurst: 10, CommandProjectPerMinute: 10}})
		fixture := newPendingDeliveryFixture(t, room, "reconnect-rate", nil)
		second := mustSend(t, room, basicMessageRequest(room, "reconnect-second", []string{fixture.agent.Member.ID}))
		simplifiedStart(t, room, fixture.agent, "first-input", "live", fixture.delivery.ID)
		if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		reconnected := mustAttachAgent(t, room, "reconnect-rate")
		mustPublishReadyAgent(t, room, reconnected)
		if reconnected.Member.ID != fixture.agent.Member.ID {
			t.Fatal("reconnect changed identity")
		}
		request := StartDeliveryInputRequest{IdempotencyKey: "reconnected-input", Kind: "backlog"}
		if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(reconnected.Issued.Session), request); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("reconnect bypassed rate=%v", err)
		}
		row, err := room.repo.GetDelivery(room.ctx, *second.RecipientResults[0].DeliveryID)
		if err != nil || row.State != DeliveryPending {
			t.Fatalf("rate mutated pending=%#v err=%v", row, err)
		}
		room.clock.Advance(time.Minute)
		mustPublishReadyAgent(t, room, reconnected)
		input := simplifiedStart(t, room, reconnected, "refilled-input", "backlog", "")
		if input.DeliveryCount != 1 {
			t.Fatalf("refill input=%#v", input)
		}
	})
	t.Run("project scope across agents", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{CommandAgentBurst: 10, CommandAgentPerMinute: 10, CommandProjectBurst: 2, CommandProjectPerMinute: 1}})
		fixtures := []pendingDeliveryFixture{newPendingDeliveryFixture(t, room, "project-a", nil), newPendingDeliveryFixture(t, room, "project-b", nil), newPendingDeliveryFixture(t, room, "project-c", nil)}
		for _, fixture := range fixtures[:2] {
			simplifiedStart(t, room, fixture.agent, "project-start", "live", fixture.delivery.ID)
		}
		before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		request := StartDeliveryInputRequest{IdempotencyKey: "project-third", Kind: "live", DeliveryID: fixtures[2].delivery.ID, ExpectedRevision: 1}
		if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(fixtures[2].agent.Issued.Session), request); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("project rate=%v", err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", before)
	})
	t.Run("whole backlog charges once", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{CommandAgentBurst: 1, CommandAgentPerMinute: 1, CommandProjectBurst: 1, CommandProjectPerMinute: 1}})
		fixture := newPendingDeliveryFixture(t, room, "group-rate", nil)
		for _, key := range []string{"group-second", "group-third"} {
			mustSend(t, room, basicMessageRequest(room, key, []string{fixture.agent.Member.ID}))
		}
		input := simplifiedStart(t, room, fixture.agent, "whole-backlog", "backlog", "")
		if input.DeliveryCount != 3 {
			t.Fatalf("group=%#v", input)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM deliveries WHERE state='executing'", 3)
	})
}

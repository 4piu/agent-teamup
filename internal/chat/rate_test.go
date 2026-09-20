package chat

import (
	"encoding/json"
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

		// Durable replay precedes rate charging and capability/latest drift.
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
		invalid.Importance = "impossible"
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

func TestDeliveryCommandRateAgentProjectReplayAndValidation(t *testing.T) {
	t.Run("agent scope start finish and replay", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CommandAgentBurst: 2, CommandAgentPerMinute: 1,
			CommandProjectBurst: 20, CommandProjectPerMinute: 20,
		}})
		fixture := newPendingDeliveryFixture(t, room, "command-agent-rate",
			json.RawMessage(`{"type":"object"}`))
		started, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
		if err != nil {
			t.Fatal(err)
		}
		finish := FinishDeliveryRequest{ExpectedRevision: 2, Outcome: DeliverySucceeded,
			Code: "done", Summary: "The operation completed.", Result: json.RawMessage(`{}`)}
		finished, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
			started.Delivery.ID, finish)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
			started.Delivery.ID, finish)
		if err != nil || !replay.Replayed || replay.Delivery.ID != finished.Delivery.ID {
			t.Fatalf("finish replay after exhausted bucket = %#v, %v", replay, err)
		}
	})

	t.Run("invalid precondition does not charge", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CommandAgentBurst: 1, CommandAgentPerMinute: 1,
			CommandProjectBurst: 10, CommandProjectPerMinute: 10,
		}})
		fixture := newPendingDeliveryFixture(t, room, "command-invalid-rate", nil)
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 2}); !errors.Is(err, ErrStaleRevision) {
			t.Fatalf("invalid start precondition = %v", err)
		}
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatalf("invalid precondition consumed rate = %v", err)
		}
	})

	t.Run("unsupported valid start is charged", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CommandAgentBurst: 1, CommandAgentPerMinute: 1,
			CommandProjectBurst: 10, CommandProjectPerMinute: 10,
		}})
		fixture := newPendingDeliveryFixture(t, room, "command-unsupported-rate", nil)
		secondRequest := basicMessageRequest(room, "unsupported-second", []string{fixture.agent.Member.ID})
		secondRequest.Method = DeliveryMethod{ID: "fixture/queue", ContractVersion: 1,
			Arguments: json.RawMessage(`{"value":1}`)}
		second, err := room.repo.SendMessage(room.ctx, room.actor, secondRequest)
		if err != nil {
			t.Fatal(err)
		}
		empty := validAgentStatus(room.clock.Now())
		empty.Methods = []AgentMethod{}
		if _, err := room.repo.PublishAgentStatus(room.ctx, fixture.agent.Issued.Handle, empty); err != nil {
			t.Fatal(err)
		}
		first, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
		if err != nil || first.Disposition != StartDeliveryTerminal || first.Delivery.State != DeliveryFailed {
			t.Fatalf("unsupported first start = %#v, %v", first, err)
		}
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			second.Deliveries[0].ID, StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("unsupported second start rate = %v", err)
		}
		unchanged, err := room.repo.GetDelivery(room.ctx, second.Deliveries[0].ID)
		if err != nil || unchanged.State != DeliveryPending || unchanged.Revision != 1 {
			t.Fatalf("rate rejection mutated delivery = %#v, %v", unchanged, err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", beforeEvents)
	})

	t.Run("stable member across reconnect", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CommandAgentBurst: 1, CommandAgentPerMinute: 1,
			CommandProjectBurst: 10, CommandProjectPerMinute: 10,
		}})
		fixture := newPendingDeliveryFixture(t, room, "command-reconnect-rate", nil)
		secondRequest := basicMessageRequest(room, "reconnect-second", []string{fixture.agent.Member.ID})
		secondRequest.Method = DeliveryMethod{ID: "fixture/queue", ContractVersion: 1,
			Arguments: json.RawMessage(`{"value":1}`)}
		second, err := room.repo.SendMessage(room.ctx, room.actor, secondRequest)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		reconnected, err := room.repo.IssueAgentSession(room.ctx, testAgentRequest("command-reconnect-rate"))
		if err != nil {
			t.Fatal(err)
		}
		status := validAgentStatus(room.clock.Now())
		status.Methods = []AgentMethod{{
			MethodID: "fixture/queue", ContractVersion: 1, DisplayLabel: "Fixture queue",
			ArgumentsSchema:       json.RawMessage(`{"type":"object","required":["value"],"properties":{"value":{"type":"integer"}},"additionalProperties":false}`),
			MaximumArgumentsBytes: maxMethodArguments, SuccessBoundary: "The fixture durably records the queue entry.",
		}}
		if _, err := room.repo.PublishAgentStatus(room.ctx, reconnected.Issued.Handle, status); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.StartDelivery(room.ctx, reconnected.Issued.Handle,
			second.Deliveries[0].ID, StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("reconnect bypassed stable member rate = %v", err)
		}
		room.clock.Advance(time.Minute)
		if _, err := room.repo.StartDelivery(room.ctx, reconnected.Issued.Handle,
			second.Deliveries[0].ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatalf("refilled command bucket = %v", err)
		}
	})

	t.Run("project scope across agents", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CommandAgentBurst: 10, CommandAgentPerMinute: 10,
			CommandProjectBurst: 2, CommandProjectPerMinute: 1,
		}})
		fixtures := []pendingDeliveryFixture{
			newPendingDeliveryFixture(t, room, "command-project-a", nil),
			newPendingDeliveryFixture(t, room, "command-project-b", nil),
			newPendingDeliveryFixture(t, room, "command-project-c", nil),
		}
		for _, fixture := range fixtures[:2] {
			if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
				fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
				t.Fatal(err)
			}
		}
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		_, err := room.repo.StartDelivery(room.ctx, fixtures[2].agent.Issued.Handle,
			fixtures[2].delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("project command limit = %v", err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", beforeEvents)
	})
}

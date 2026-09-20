package chat

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

type failedDeliveryFixture struct {
	pendingDeliveryFixture
	failed Delivery
}

func newFailedDeliveryFixture(t *testing.T, room *roomFixture, subject string) failedDeliveryFixture {
	t.Helper()
	fixture := newPendingDeliveryFixture(t, room, subject, nil)
	started, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
	if err != nil || started.Disposition != StartDeliveryExecute {
		t.Fatalf("start predecessor: %#v, %v", started, err)
	}
	finished, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, FinishDeliveryRequest{
			ExpectedRevision: 2, Outcome: DeliveryFailed,
			Code: "definite_failure", Summary: "The fixture proved no effect.",
		})
	if err != nil {
		t.Fatal(err)
	}
	return failedDeliveryFixture{pendingDeliveryFixture: fixture, failed: finished.Delivery}
}

func redeliveryRequest(fixture failedDeliveryFixture, key string) RedeliveryRequest {
	return RedeliveryRequest{
		IdempotencyKey: key, RecipientMemberID: fixture.agent.Member.ID,
		PredecessorDeliveryID: fixture.failed.ID,
		Method: DeliveryMethod{
			ID: "fixture/queue", ContractVersion: 1,
			Arguments: json.RawMessage(`{"value":1}`),
		},
	}
}

func TestRedeliveryAtomicCreateCanonicalReplayAndConflict(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newFailedDeliveryFixture(t, room, "redelivery-create")
	request := redeliveryRequest(fixture, "redelivery-key")
	beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")

	created, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	if created.Replayed || created.Delivery.State != DeliveryPending ||
		created.Delivery.Revision != 1 || created.Delivery.PredecessorDeliveryID != fixture.failed.ID ||
		created.Delivery.MessageID != fixture.message.ID ||
		created.Delivery.RecipientMemberID != fixture.agent.Member.ID ||
		string(created.Delivery.Arguments) != `{"value":1}` || created.Delivery.CreationSequence <= fixture.delivery.CreationSequence {
		t.Fatalf("created redelivery = %#v", created)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = 'delivery.created' AND affected_entity_id = ? AND affected_revision = 1`,
		1, created.Delivery.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM idempotency_records
WHERE operation = 'delivery.redeliver' AND result_delivery_id = ?`, 1, created.Delivery.ID)
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeEvents+1 {
		t.Fatalf("event count = %d, want %d", got, beforeEvents+1)
	}

	equivalent := request
	equivalent.Method.Arguments = json.RawMessage(` { "value": 1.0 } `)
	replay, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, equivalent)
	if err != nil || !replay.Replayed || replay.Delivery.ID != created.Delivery.ID {
		t.Fatalf("canonical replay = %#v, %v", replay, err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeEvents+1 {
		t.Fatal("replay appended an event")
	}

	conflict := request
	conflict.Method.Arguments = json.RawMessage(`{"value":2}`)
	if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, conflict); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key changed digest = %v", err)
	}

	lost := request
	lost.IdempotencyKey = "different-key"
	if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, lost); !errors.Is(err, ErrDeliveryNotLatest) {
		t.Fatalf("different key after successor = %v", err)
	} else {
		var detail *DeliveryNotLatestError
		if !errors.As(err, &detail) || detail.LatestID != created.Delivery.ID ||
			detail.LatestState != DeliveryPending || detail.LatestRevision != 1 {
			t.Fatalf("latest detail = %#v", detail)
		}
	}
}

func TestRedeliveryAuthorizationOperatorOriginalSenderAndCoordinator(t *testing.T) {
	t.Run("unattached operator", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "redelivery-unattached-operator")
		operator, err := room.repo.IssueOperatorSession(room.ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, ActorFromSession(operator.Session),
			fixture.message.ID, redeliveryRequest(fixture, "operator-key")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("original agent only", func(t *testing.T) {
		room := newRoomFixture(t)
		recipient := mustAttachAgent(t, room, "redelivery-agent-recipient")
		mustAdvertiseMethod(t, room, recipient, "fixture/queue",
			json.RawMessage(`{"type":"object"}`), maxMethodArguments)
		sender := mustAttachAgent(t, room, "redelivery-agent-sender")
		request := basicMessageRequest(room, "agent-origin", []string{recipient.Member.ID})
		request.Method = DeliveryMethod{ID: "fixture/queue", ContractVersion: 1, Arguments: json.RawMessage(`{}`)}
		accepted, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), request)
		if err != nil {
			t.Fatal(err)
		}
		started, err := room.repo.StartDelivery(room.ctx, recipient.Issued.Handle,
			accepted.Deliveries[0].ID, StartDeliveryRequest{ExpectedRevision: 1})
		if err != nil {
			t.Fatal(err)
		}
		finished, err := room.repo.FinishDelivery(room.ctx, recipient.Issued.Handle,
			started.Delivery.ID, FinishDeliveryRequest{ExpectedRevision: 2, Outcome: DeliveryFailed,
				Code: "no_effect", Summary: "No effect occurred."})
		if err != nil {
			t.Fatal(err)
		}
		redeliver := RedeliveryRequest{
			IdempotencyKey: "agent-original-key", RecipientMemberID: recipient.Member.ID,
			PredecessorDeliveryID: finished.Delivery.ID,
			Method:                DeliveryMethod{ID: "fixture/queue", ContractVersion: 1, Arguments: json.RawMessage(`{}`)},
		}

		coordinator := mustAttachAgent(t, room, "redelivery-coordinator")
		profiled, err := room.repo.SetAgentProfile(room.ctx, room.actor, coordinator.Member.ID,
			coordinator.Member.Revision, ProfileCoordinator)
		if err != nil || profiled.Profile != ProfileCoordinator {
			t.Fatalf("profile coordinator = %#v, %v", profiled, err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, ActorFromSession(coordinator.Issued.Session),
			accepted.Message.ID, redeliver); !errors.Is(err, ErrForbidden) {
			t.Fatalf("unrelated coordinator redelivery = %v", err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, ActorFromSession(sender.Issued.Session),
			accepted.Message.ID, redeliver); err != nil {
			t.Fatalf("original sender redelivery = %v", err)
		}
	})
}

func TestRedeliveryRejectsStateScopePresenceAndCapabilityDrift(t *testing.T) {
	t.Run("message recipient mismatch", func(t *testing.T) {
		room := newRoomFixture(t)
		first := newFailedDeliveryFixture(t, room, "redelivery-scope-first")
		second := newFailedDeliveryFixture(t, room, "redelivery-scope-second")
		request := redeliveryRequest(first, "scope-key")
		request.RecipientMemberID = second.agent.Member.ID
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, first.message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
			t.Fatalf("recipient mismatch = %v", err)
		}
		request = redeliveryRequest(first, "message-scope-key")
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, second.message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
			t.Fatalf("message mismatch = %v", err)
		}
	})

	for _, outcome := range []DeliveryState{DeliverySucceeded, DeliveryOutcomeUnknown} {
		t.Run(string(outcome), func(t *testing.T) {
			room := newRoomFixture(t)
			fixture := newPendingDeliveryFixture(t, room, "not-redeliverable-"+string(outcome), nil)
			started, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
				fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
			if err != nil {
				t.Fatal(err)
			}
			finished, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
				started.Delivery.ID, FinishDeliveryRequest{ExpectedRevision: 2, Outcome: outcome,
					Code: "terminal", Summary: "Terminal outcome."})
			if err != nil {
				t.Fatal(err)
			}
			request := RedeliveryRequest{IdempotencyKey: "terminal-key",
				RecipientMemberID: fixture.agent.Member.ID, PredecessorDeliveryID: finished.Delivery.ID,
				Method: DeliveryMethod{ID: "fixture/queue", ContractVersion: 1, Arguments: json.RawMessage(`{"value":1}`)}}
			if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
				t.Fatalf("terminal state %s = %v", outcome, err)
			}
		})
	}

	t.Run("offline", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "redelivery-offline")
		if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "offline-key")); !errors.Is(err, ErrAgentOffline) {
			t.Fatalf("offline redelivery = %v", err)
		}
	})

	t.Run("dismissed", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "redelivery-dismissed")
		if _, err := room.repo.DismissMember(room.ctx, room.actor, fixture.agent.Member.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "dismissed-key")); !errors.Is(err, ErrMemberDismissed) {
			t.Fatalf("dismissed redelivery = %v", err)
		}
	})

	t.Run("status removed", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "redelivery-status-removed")
		empty := validAgentStatus(room.clock.Now())
		empty.Methods = []AgentMethod{}
		if _, err := room.repo.PublishAgentStatus(room.ctx, fixture.agent.Issued.Handle, empty); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "removed-key")); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("removed capability redelivery = %v", err)
		}
	})

	t.Run("cancelled remains ineligible after restoration", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newPendingDeliveryFixture(t, room, "redelivery-cancelled", nil)
		if _, err := room.repo.DismissMember(room.ctx, room.actor, fixture.agent.Member.ID); err != nil {
			t.Fatal(err)
		}
		cancelled, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
		if err != nil || cancelled.State != DeliveryCancelled {
			t.Fatalf("dismissal delivery = %#v, %v", cancelled, err)
		}
		if _, err := room.repo.RestoreMember(room.ctx, room.actor, fixture.agent.Member.ID); err != nil {
			t.Fatal(err)
		}
		restored := mustAttachAgent(t, room, "redelivery-cancelled")
		mustAdvertiseMethod(t, room, restored, "fixture/queue",
			json.RawMessage(`{"type":"object"}`), maxMethodArguments)
		request := RedeliveryRequest{IdempotencyKey: "cancelled-key",
			RecipientMemberID: restored.Member.ID, PredecessorDeliveryID: cancelled.ID,
			Method: DeliveryMethod{ID: "fixture/queue", ContractVersion: 1,
				Arguments: json.RawMessage(`{"value":1}`)}}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
			t.Fatalf("cancelled predecessor after restore = %v", err)
		}
	})

	t.Run("reconnected schema drift", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "redelivery-schema-drift")
		if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		reconnected := mustAttachAgent(t, room, "redelivery-schema-drift")
		status := validAgentStatus(room.clock.Now())
		status.Methods = []AgentMethod{{
			MethodID: "fixture/queue", ContractVersion: 1, DisplayLabel: "Changed contract",
			ArgumentsSchema:       json.RawMessage(`{"type":"object","required":["value"],"properties":{"value":{"type":"string"}},"additionalProperties":false}`),
			MaximumArgumentsBytes: maxMethodArguments, SuccessBoundary: "Changed connector boundary.",
		}}
		if _, err := room.repo.PublishAgentStatus(room.ctx, reconnected.Issued.Handle, status); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "schema-drift-key")); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("schema drift redelivery = %v", err)
		}
	})
}

func TestRedeliveryReplayPrecedesCapabilityAndSuccessorStateDrift(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newFailedDeliveryFixture(t, room, "redelivery-replay-drift")
	request := redeliveryRequest(fixture, "replay-drift-key")
	created, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	started, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		created.Delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
	if err != nil || started.Delivery.State != DeliveryExecuting {
		t.Fatalf("start successor = %#v, %v", started, err)
	}
	empty := validAgentStatus(room.clock.Now())
	empty.Methods = []AgentMethod{}
	if _, err := room.repo.PublishAgentStatus(room.ctx, fixture.agent.Issued.Handle, empty); err != nil {
		t.Fatal(err)
	}
	replay, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request)
	if err != nil || !replay.Replayed || replay.Delivery.ID != created.Delivery.ID ||
		replay.Delivery.State != DeliveryExecuting || replay.Delivery.Revision != 2 {
		t.Fatalf("replay after capability/state drift = %#v, %v", replay, err)
	}
}

func TestRedeliveryUniqueSuccessorRaceAndRollback(t *testing.T) {
	t.Run("race", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "redelivery-race")
		const callers = 12
		results := make(chan RedeliveryResult, callers)
		errs := make(chan error, callers)
		var wait sync.WaitGroup
		for index := 0; index < callers; index++ {
			wait.Add(1)
			go func(index int) {
				defer wait.Done()
				request := redeliveryRequest(fixture, "race-key-"+string(rune('a'+index)))
				result, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request)
				if err != nil {
					errs <- err
					return
				}
				results <- result
			}(index)
		}
		wait.Wait()
		close(results)
		close(errs)
		if got := len(results); got != 1 {
			t.Fatalf("successful racers = %d, want 1", got)
		}
		for err := range errs {
			if !errors.Is(err, ErrDeliveryNotLatest) {
				t.Errorf("race loser = %v", err)
			}
		}
		assertCountArgs(t, room.store.DB(),
			"SELECT count(*) FROM deliveries WHERE predecessor_delivery_id = ?", 1, fixture.failed.ID)
	})

	t.Run("event failure rolls back", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "redelivery-rollback")
		beforeDeliveries := queryCount(t, room.store.DB(), "SELECT count(*) FROM deliveries")
		beforeSequences := queryCount(t, room.store.DB(), "SELECT count(*) FROM delivery_creation_sequences")
		if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_redelivery_event
BEFORE INSERT ON durable_events WHEN NEW.event_type = 'delivery.created'
BEGIN SELECT RAISE(FAIL, 'injected redelivery event failure'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "rollback-key")); err == nil {
			t.Fatal("redelivery succeeded despite event failure")
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM deliveries", beforeDeliveries)
		assertCount(t, room.store.DB(), "SELECT count(*) FROM delivery_creation_sequences", beforeSequences)
		assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM idempotency_records
WHERE operation = 'delivery.redeliver' AND idempotency_key = ?`, 0, "rollback-key")
	})
}

func TestRedeliveryChainAndPendingLimits(t *testing.T) {
	t.Run("chain", func(t *testing.T) {
		room := newRoomFixtureWithLimits(t, Limits{MaxDeliveriesPerChain: 2})
		fixture := newFailedDeliveryFixture(t, room, "redelivery-chain-limit")
		first, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "chain-first"))
		if err != nil {
			t.Fatal(err)
		}
		started, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			first.Delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
		if err != nil {
			t.Fatal(err)
		}
		failed, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
			started.Delivery.ID, FinishDeliveryRequest{ExpectedRevision: 2, Outcome: DeliveryFailed,
				Code: "again", Summary: "Again no effect."})
		if err != nil {
			t.Fatal(err)
		}
		request := redeliveryRequest(fixture, "chain-second")
		request.PredecessorDeliveryID = failed.Delivery.ID
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request); !errors.Is(err, ErrResourceLimit) {
			t.Fatalf("chain overflow = %v", err)
		}
	})

	t.Run("recipient pending", func(t *testing.T) {
		room := newRoomFixtureWithLimits(t, Limits{MaxPendingDeliveriesPerRecipient: 1})
		fixture := newFailedDeliveryFixture(t, room, "redelivery-pending-limit")
		request := basicMessageRequest(room, "pending-blocker", []string{fixture.agent.Member.ID})
		request.Method = DeliveryMethod{ID: "fixture/queue", ContractVersion: 1,
			Arguments: json.RawMessage(`{"value":1}`)}
		if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "pending-limit-key")); !errors.Is(err, ErrResourceLimit) {
			t.Fatalf("pending limit redelivery = %v", err)
		}
	})

	t.Run("project pending", func(t *testing.T) {
		room := newRoomFixtureWithLimits(t, Limits{
			MaxPendingDeliveriesPerRecipient: 10, MaxPendingDeliveriesPerProject: 1,
		})
		fixture := newFailedDeliveryFixture(t, room, "redelivery-project-pending")
		blocker := newPendingDeliveryFixture(t, room, "redelivery-project-blocker", nil)
		if blocker.delivery.ID == "" {
			t.Fatal("missing blocker delivery")
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID,
			redeliveryRequest(fixture, "project-pending-key")); !errors.Is(err, ErrResourceLimit) {
			t.Fatalf("project pending limit redelivery = %v", err)
		}
	})

	t.Run("inbox-only history has no delivery", func(t *testing.T) {
		room := newRoomFixture(t)
		agent := mustAttachAgent(t, room, "redelivery-inbox-only")
		if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		request := basicMessageRequest(room, "inbox-only-message", []string{agent.Member.ID})
		request.OfflineAgents = OfflineAgentsInboxOnly
		accepted, err := room.repo.SendMessage(room.ctx, room.actor, request)
		if err != nil || len(accepted.Deliveries) != 0 {
			t.Fatalf("inbox-only admission = %#v, %v", accepted, err)
		}
		assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM deliveries WHERE message_id = ?", 0, accepted.Message.ID)
		attempt := RedeliveryRequest{
			IdempotencyKey: "inbox-redelivery", RecipientMemberID: agent.Member.ID,
			PredecessorDeliveryID: mustGenerateID(t, "del"),
			Method:                DeliveryMethod{ID: "fixture/queue", ContractVersion: 1, Arguments: json.RawMessage(`{}`)},
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, accepted.Message.ID, attempt); !errors.Is(err, ErrNotFound) {
			t.Fatalf("inbox-only redelivery = %v", err)
		}
	})
}

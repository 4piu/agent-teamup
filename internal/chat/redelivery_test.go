package chat

import (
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
	input := simplifiedStart(t, room, fixture.agent, "fail-"+subject, "live", fixture.delivery.ID)
	simplifiedFinish(t, room, fixture.agent, input, "failed", "no_input_effect")
	failed, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
	if err != nil || failed.State != DeliveryFailed {
		t.Fatalf("failed predecessor=%#v err=%v", failed, err)
	}
	return failedDeliveryFixture{pendingDeliveryFixture: fixture, failed: failed}
}
func redeliveryRequest(f failedDeliveryFixture, key string) RedeliveryRequest {
	return RedeliveryRequest{IdempotencyKey: key, RecipientMemberID: f.agent.Member.ID, PredecessorDeliveryID: f.failed.ID, Priority: "normal"}
}
func TestRedeliveryAtomicCreateCanonicalReplayAndConflict(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newFailedDeliveryFixture(t, room, "redelivery-create")
	request := redeliveryRequest(fixture, "redelivery-key")
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	created, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	if created.Replayed || created.Delivery.State != DeliveryPending || created.Delivery.Revision != 1 || created.Delivery.PredecessorDeliveryID != fixture.failed.ID || created.Delivery.MessageID != fixture.message.ID || created.Delivery.RecipientMemberID != fixture.agent.Member.ID || created.Delivery.Priority != "normal" || created.Delivery.CreationSequence <= fixture.delivery.CreationSequence {
		t.Fatalf("created=%#v", created)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='delivery.created' AND affected_entity_id=? AND affected_revision=1`, 1, created.Delivery.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM idempotency_records WHERE operation='delivery.redeliver' AND result_delivery_id=?`, 1, created.Delivery.ID)
	equivalent := request
	equivalent.Priority = ""
	replay, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, equivalent)
	if err != nil || !replay.Replayed || replay.Delivery.ID != created.Delivery.ID {
		t.Fatalf("default normal replay=%#v err=%v", replay, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", before+1)
	conflict := request
	conflict.Priority = "priority"
	if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, conflict); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("priority conflict=%v", err)
	}
	request.IdempotencyKey = "different-key"
	_, err = room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request)
	var detail *DeliveryNotLatestError
	if !errors.As(err, &detail) || detail.LatestID != created.Delivery.ID || detail.LatestState != DeliveryPending || detail.LatestRevision != 1 {
		t.Fatalf("latest detail=%#v err=%v", detail, err)
	}
}
func TestRedeliveryAuthorizationOperatorOriginalSenderAndCoordinator(t *testing.T) {
	t.Run("unattached operator", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "unattached-operator")
		operator, err := room.repo.IssueOperatorSession(room.ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, ActorFromSession(operator.Session), fixture.message.ID, redeliveryRequest(fixture, "operator-key")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("original agent only", func(t *testing.T) {
		room := newRoomFixture(t)
		recipient := mustAttachAgent(t, room, "agent-recipient")
		mustPublishReadyAgent(t, room, recipient)
		sender := mustAttachAgent(t, room, "agent-sender")
		accepted, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), basicMessageRequest(room, "agent-origin", []string{recipient.Member.ID}))
		if err != nil {
			t.Fatal(err)
		}
		id := *accepted.RecipientResults[0].DeliveryID
		input := simplifiedStart(t, room, recipient, "agent-origin-input", "live", id)
		simplifiedFinish(t, room, recipient, input, "failed", "no_input_effect")
		request := RedeliveryRequest{IdempotencyKey: "agent-original-key", RecipientMemberID: recipient.Member.ID, PredecessorDeliveryID: id, Priority: "priority"}
		coordinator := mustAttachAgent(t, room, "redelivery-coordinator")
		if _, err := room.repo.SetAgentProfile(room.ctx, room.actor, coordinator.Member.ID, coordinator.Member.Revision, ProfileCoordinator); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, ActorFromSession(coordinator.Issued.Session), accepted.Message.ID, request); !errors.Is(err, ErrForbidden) {
			t.Fatalf("coordinator=%v", err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, ActorFromSession(sender.Issued.Session), accepted.Message.ID, request); err != nil {
			t.Fatalf("original sender=%v", err)
		}
	})
}
func TestRedeliveryRejectsStateScopeAndInactiveMembership(t *testing.T) {
	t.Run("message recipient mismatch", func(t *testing.T) {
		room := newRoomFixture(t)
		first := newFailedDeliveryFixture(t, room, "scope-first")
		second := newFailedDeliveryFixture(t, room, "scope-second")
		request := redeliveryRequest(first, "scope-key")
		request.RecipientMemberID = second.agent.Member.ID
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, first.message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
			t.Fatalf("recipient mismatch=%v", err)
		}
		request = redeliveryRequest(first, "message-key")
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, second.message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
			t.Fatalf("message mismatch=%v", err)
		}
	})
	for _, state := range []DeliveryState{DeliveryPending, DeliveryExecuting, DeliverySucceeded, DeliveryOutcomeUnknown} {
		t.Run(string(state), func(t *testing.T) {
			room := newRoomFixture(t)
			fixture := newPendingDeliveryFixture(t, room, "ineligible-"+string(state), nil)
			if state != DeliveryPending {
				input := simplifiedStart(t, room, fixture.agent, "state-input", "live", fixture.delivery.ID)
				if state != DeliveryExecuting {
					boundary := "accepted"
					if state == DeliveryOutcomeUnknown {
						boundary = "unknown"
					}
					simplifiedFinish(t, room, fixture.agent, input, string(state), boundary)
				}
			}
			request := RedeliveryRequest{IdempotencyKey: "state-key", RecipientMemberID: fixture.agent.Member.ID, PredecessorDeliveryID: fixture.delivery.ID, Priority: "normal"}
			if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
				t.Fatalf("ineligible %s=%v", state, err)
			}
		})
	}
	t.Run("dismissed", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newFailedDeliveryFixture(t, room, "dismissed")
		if _, err := room.repo.DismissMember(room.ctx, room.actor, fixture.agent.Member.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, redeliveryRequest(fixture, "dismissed-key")); !errors.Is(err, ErrMemberDismissed) {
			t.Fatalf("dismissed=%v", err)
		}
	})
	t.Run("cancelled remains ineligible after a rejoin", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newPendingDeliveryFixture(t, room, "cancelled", nil)
		if _, err := room.repo.DismissMember(room.ctx, room.actor, fixture.agent.Member.ID); err != nil {
			t.Fatal(err)
		}
		cancelled, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
		if err != nil || cancelled.State != DeliveryCancelled {
			t.Fatalf("cancelled=%#v err=%v", cancelled, err)
		}
		enableDismissedRejoin(t, room)
		replacement := mustRejoinAgent(t, room, "cancelled", "rejoin-1")
		if replacement.Member.ID == fixture.agent.Member.ID {
			t.Fatal("rejoin revived the dismissed member")
		}
		request := RedeliveryRequest{IdempotencyKey: "cancelled-key", RecipientMemberID: replacement.Member.ID, PredecessorDeliveryID: cancelled.ID, Priority: "normal"}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
			t.Fatalf("cancelled restore=%v", err)
		}
	})
}
func TestRedeliveryOfflinePausedAndUnsupportedConditionsQueue(t *testing.T) {
	for _, condition := range []string{"offline", "paused", "unsupported", "reconnected"} {
		t.Run(condition, func(t *testing.T) {
			room := newRoomFixture(t)
			fixture := newFailedDeliveryFixture(t, room, "redelivery-"+condition)
			switch condition {
			case "offline":
				if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err != nil {
					t.Fatal(err)
				}
			case "paused":
				if _, err := room.repo.ManagedFence(room.ctx, ManagedServiceActor{Actor: room.actor}, fixture.agent.Member.ID, ManagedFenceRequest{OperationToken: "redelivery-pause"}); err != nil {
					t.Fatal(err)
				}
			case "unsupported":
				simplifiedStatus(t, room, fixture.agent, "unknown", NativeSupport{})
			case "reconnected":
				if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err != nil {
					t.Fatal(err)
				}
				restored := mustAttachAgent(t, room, "redelivery-"+condition)
				if restored.Member.ID != fixture.agent.Member.ID {
					t.Fatal("identity drift")
				}
				simplifiedStatus(t, room, restored, "unavailable", NativeSupport{})
			}
			result, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, redeliveryRequest(fixture, "condition-key"))
			if err != nil || result.Delivery.State != DeliveryPending {
				t.Fatalf("%s admission=%#v err=%v", condition, result, err)
			}
			var dispatch string
			var why *string
			if err := room.store.DB().QueryRow("SELECT dispatch_mode,pending_reason_json FROM deliveries WHERE delivery_id=?", result.Delivery.ID).Scan(&dispatch, &why); err != nil || dispatch != "deferred" || why == nil {
				t.Fatalf("condition %s dispatch=%s reason=%v err=%v", condition, dispatch, why, err)
			}
		})
	}
}
func TestRedeliveryReplayPrecedesAvailabilityAndSuccessorStateDrift(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newFailedDeliveryFixture(t, room, "replay-drift")
	request := redeliveryRequest(fixture, "replay-drift-key")
	created, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	simplifiedStart(t, room, fixture.agent, "successor-input", "live", created.Delivery.ID)
	simplifiedStatus(t, room, fixture.agent, "unavailable", NativeSupport{})
	replay, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request)
	if err != nil || !replay.Replayed || replay.Delivery.ID != created.Delivery.ID || replay.Delivery.State != DeliveryExecuting || replay.Delivery.Revision != 2 {
		t.Fatalf("drift replay=%#v err=%v", replay, err)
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
		fixture := newFailedDeliveryFixture(t, room, "chain-limit")
		first, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, redeliveryRequest(fixture, "chain-first"))
		if err != nil {
			t.Fatal(err)
		}
		input := simplifiedStart(t, room, fixture.agent, "chain-input", "live", first.Delivery.ID)
		simplifiedFinish(t, room, fixture.agent, input, "failed", "no_input_effect")
		request := redeliveryRequest(fixture, "chain-second")
		request.PredecessorDeliveryID = first.Delivery.ID
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, request); !errors.Is(err, ErrResourceLimit) {
			t.Fatalf("chain limit=%v", err)
		}
	})
	for _, scope := range []string{"recipient", "project"} {
		t.Run(scope+" pending", func(t *testing.T) {
			limits := Limits{MaxPendingDeliveriesPerRecipient: 1}
			if scope == "project" {
				limits = Limits{MaxPendingDeliveriesPerRecipient: 10, MaxPendingDeliveriesPerProject: 1}
			}
			room := newRoomFixtureWithLimits(t, limits)
			fixture := newFailedDeliveryFixture(t, room, "pending-limit-"+scope)
			memberID := fixture.agent.Member.ID
			if scope == "project" {
				agent := mustAttachAgent(t, room, "project-blocker")
				memberID = agent.Member.ID
			}
			mustSend(t, room, basicMessageRequest(room, "pending-blocker", []string{memberID}))
			if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, fixture.message.ID, redeliveryRequest(fixture, "pending-key")); !errors.Is(err, ErrResourceLimit) {
				t.Fatalf("%s pending limit=%v", scope, err)
			}
		})
	}
	t.Run("offline pending is not redeliverable", func(t *testing.T) {
		room := newRoomFixture(t)
		agent := mustAttachAgent(t, room, "offline-pending")
		if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		result := mustSend(t, room, basicMessageRequest(room, "offline-message", []string{agent.Member.ID}))
		if len(result.RecipientResults) != 1 || result.RecipientResults[0].DeliveryID == nil {
			t.Fatalf("offline result=%#v", result)
		}
		assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM deliveries WHERE message_id=?", 1, result.Message.ID)
		request := RedeliveryRequest{IdempotencyKey: "pending-redelivery", RecipientMemberID: agent.Member.ID, PredecessorDeliveryID: *result.RecipientResults[0].DeliveryID, Priority: "normal"}
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, result.Message.ID, request); !errors.Is(err, ErrDeliveryNotRedeliverable) {
			t.Fatalf("pending redelivery=%v", err)
		}
		request.PredecessorDeliveryID = mustGenerateID(t, "del")
		if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, result.Message.ID, request); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing predecessor=%v", err)
		}
	})
}

package chat

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestPriorityReceiptCombinationsDoNotPermitFallbackAfterUncertainty(t *testing.T) {
	cases := []struct {
		name, outcome, boundary, action, priorityOutcome string
		valid                                            bool
	}{
		{"steer applied", "succeeded", "steered", "steer", "applied", true},
		{"interrupt applied", "succeeded", "interrupted_and_accepted", "interrupt", "applied", true},
		{"interrupt native queued", "succeeded", "native_queue", "interrupt", "applied", true},
		{"interrupt rejected new input", "deferred", "no_input_effect", "interrupt", "applied", true},
		{"interrupt definite input failure", "failed", "no_input_effect", "interrupt", "applied", true},
		{"interrupt uncertain new input", "outcome_unknown", "unknown", "interrupt", "applied", true},
		{"uncertain steer", "outcome_unknown", "unknown", "steer", "unknown", true},
		{"uncertain cancellation", "outcome_unknown", "unknown", "interrupt", "unknown", true},
		{"uncertain steer handback", "deferred", "no_input_effect", "steer", "unknown", false},
		{"uncertain cancellation failure", "failed", "no_input_effect", "interrupt", "unknown", false},
		{"uncertain steer success", "succeeded", "accepted", "steer", "unknown", false},
		{"steer applied ordinary acceptance", "succeeded", "accepted", "steer", "applied", false},
		{"steer applied native queue", "succeeded", "native_queue", "steer", "applied", false},
		{"steer applied deferred", "deferred", "no_input_effect", "steer", "applied", false},
		{"interrupt applied unnamed acceptance", "succeeded", "accepted", "interrupt", "applied", false},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			room := newRoomFixture(t)
			agent := mustAttachAgent(t, room, "priority-proof")
			simplifiedStatus(t, room, agent, "busy", NativeSupport{Start: true, Queue: true, Steer: true, Interrupt: true})
			sent := simplifiedSend(t, room, agent.Member.ID, "priority", "priority", "")
			input := simplifiedStart(t, room, agent, "start", "live", sent.Deliveries[0].ID)
			request := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: item.outcome, Boundary: item.boundary, PriorityResult: &PriorityResult{Action: item.action, Outcome: item.priorityOutcome}}
			if item.outcome != "succeeded" {
				request.Reason = reason("native_receipt", "Native receipt established this effect boundary.")
			}
			finished, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, request)
			if !item.valid {
				if !errors.Is(err, ErrInvalidRequest) {
					t.Fatalf("invalid priority proof %#v -> %v", request, err)
				}
				assertLifecycleDelivery(t, room, sent.Deliveries[0].ID, DeliveryExecuting, "")
				assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM delivery_inputs WHERE input_id=? AND state='executing' AND receipt_json IS NULL", 1, input.ID)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			result, err := room.repo.WaitSendMessage(room.ctx, room.actor, sent, time.Nanosecond)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(result.RecipientResults[0].PriorityResult, request.PriorityResult) {
				t.Fatalf("priority result %#v != %#v", result.RecipientResults[0].PriorityResult, request.PriorityResult)
			}
			if item.outcome == "deferred" {
				if result.RecipientResults[0].Disposition != "queued" || result.RecipientResults[0].QueueLocation == nil || *result.RecipientResults[0].QueueLocation != "teamup" {
					t.Fatalf("confirmed cancellation handback %#v", result)
				}
				simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
				backlog := simplifiedStart(t, room, agent, "ordinary-backlog", "backlog", "")
				if backlog.Priority != "normal" {
					t.Fatalf("retained priority input became another interrupt %#v", backlog)
				}
			}
			replay, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, request)
			if err != nil || !replay.Replayed || !reflect.DeepEqual(replay.Input.Receipt, finished.Input.Receipt) {
				t.Fatalf("priority receipt replay %#v, %v", replay, err)
			}
		})
	}
}

func TestMixedChannelHandbackDeletionAndReceiptPurge(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "mixed-delete")
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "mixed-channel", "Erase", "")
	if err != nil {
		t.Fatal(err)
	}
	simplifiedStatus(t, room, agent, "busy", NativeSupport{Start: true})
	erased := simplifiedSend(t, room, agent.Member.ID, "erased", "normal", channel.ID)
	survives := simplifiedSend(t, room, agent.Member.ID, "survives", "normal", "")
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
	input := simplifiedStart(t, room, agent, "mixed-input", "backlog", "")
	reached := make(chan struct{})
	release := make(chan struct{})
	deleted := make(chan error, 1)
	go func() {
		deleted <- room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, func(context.Context, string, int64, []string) (ChannelDeleteGuard, error) {
			close(reached)
			<-release
			return &fixtureDeleteGuard{}, nil
		})
	}()
	// Observe the installed deletion fence through the serialized repository.
	for {
		room.repo.mu.Lock()
		_, fenced := room.repo.deletingChannels[channel.ID]
		room.repo.mu.Unlock()
		if fenced {
			break
		}
		time.Sleep(time.Millisecond)
	}
	request := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "deferred", Boundary: "no_input_effect", Reason: reason("native_busy", "Whole batch rejected with no input effect.")}
	finished, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	<-reached
	if finished.Input.Receipt.Outcome != "deferred" || len(finished.Input.Receipt.Deliveries) != 2 {
		t.Fatalf("mixed receipt %#v", finished)
	}
	assertLifecycleDelivery(t, room, erased.Deliveries[0].ID, DeliveryFailed, "channel_deleting")
	assertLifecycleDelivery(t, room, survives.Deliveries[0].ID, DeliveryPending, "")
	proof, _ := json.Marshal(finished.Input.Receipt)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM deliveries WHERE delivery_id=? AND result_json=?", 1, erased.Deliveries[0].ID, string(proof))
	newer := simplifiedStart(t, room, agent, "surviving-input", "backlog", "")
	if newer.DeliveryCount != 1 {
		t.Fatalf("overlapping snapshot %#v", newer)
	}
	replay, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, request)
	if err != nil || !replay.Replayed || !reflect.DeepEqual(replay.Input.Receipt, finished.Input.Receipt) {
		t.Fatalf("mixed old replay %#v, %v", replay, err)
	}
	close(release)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, request); !errors.Is(err, ErrInputConsumed) {
		t.Fatalf("purged replay %v", err)
	}
	simplifiedFinish(t, room, agent, newer, "succeeded", "accepted")
}

func TestCompoundHistoryReadVersusDeleteUsesOneSnapshot(t *testing.T) {
	for _, kind := range []string{"get", "list"} {
		t.Run(kind, func(t *testing.T) {
			reached := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			room := newRoomFixtureWithConfig(t, Config{})
			// Set before any request goroutine exists; only request paths read it.
			room.repo.messageReadAfterEnvelope = func() { once.Do(func() { close(reached); <-release }) }
			channel, err := room.repo.CreateChannel(room.ctx, room.actor, "coherent", "Delete", "")
			if err != nil {
				t.Fatal(err)
			}
			first := mustAttachAgent(t, room, "first")
			second := mustAttachAgent(t, room, "second")
			original, err := room.repo.SendMessage(room.ctx, room.actor, SendMessageRequest{IdempotencyKey: "coherent", ChannelID: channel.ID, RecipientIDs: []string{room.boot.Human.ID, first.Member.ID, second.Member.ID}, Priority: "normal", ContentFormat: "text/plain", ContentText: "Original complete envelope."})
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				message Message
				err     error
			}
			read := make(chan result, 1)
			go func() {
				if kind == "get" {
					message, err := room.repo.GetMessage(room.ctx, original.Message.ID)
					read <- result{message, err}
				} else {
					page, err := room.repo.ListMessages(room.ctx, MessageFilter{ChannelID: channel.ID})
					var message Message
					if len(page.Messages) > 0 {
						message = page.Messages[0]
					}
					read <- result{message, err}
				}
			}()
			<-reached
			if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
				t.Fatal(err)
			}
			close(release)
			captured := <-read
			if captured.err != nil || !reflect.DeepEqual(captured.message, original.Message) {
				t.Fatalf("torn %s %#v, %v; original %#v", kind, captured.message, captured.err, original.Message)
			}
			if _, err := room.repo.GetMessage(room.ctx, original.Message.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("postdelete content %v", err)
			}
		})
	}
}

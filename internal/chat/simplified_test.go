package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func simplifiedStatus(t *testing.T, room *roomFixture, agent AgentAttachment, status string, support NativeSupport) {
	t.Helper()
	observed := room.clock.Now()
	request := AgentStatusRequest{Status: status, ObservedAt: &observed, NativeSupport: support}
	if status == "unavailable" {
		request.Reason = reason("quota", "Native quota is temporarily unavailable.")
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); err != nil {
		t.Fatal(err)
	}
}
func simplifiedSend(t *testing.T, room *roomFixture, memberID, key, priority, channelID string) SendMessageResult {
	t.Helper()
	if channelID == "" {
		channelID = room.boot.Global.ID
	}
	result, err := room.repo.SendMessage(room.ctx, room.actor, SendMessageRequest{IdempotencyKey: key, ChannelID: channelID, RecipientIDs: []string{memberID}, Priority: priority, ContentFormat: "text/plain", ContentText: key})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func simplifiedStart(t *testing.T, room *roomFixture, agent AgentAttachment, key, kind, deliveryID string) DeliveryInput {
	t.Helper()
	request := StartDeliveryInputRequest{IdempotencyKey: key, Kind: kind, DeliveryID: deliveryID}
	if kind == "live" {
		request.ExpectedRevision = 1
	}
	result, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), request)
	if err != nil || result.Input == nil {
		t.Fatalf("start %#v: %#v, %v", request, result, err)
	}
	return *result.Input
}
func simplifiedFinish(t *testing.T, room *roomFixture, agent AgentAttachment, input DeliveryInput, outcome, boundary string) FinishDeliveryInputResult {
	t.Helper()
	request := FinishDeliveryInputRequest{ExpectedRevision: input.Revision, Outcome: outcome, Boundary: boundary}
	if outcome != "succeeded" {
		request.Reason = reason("native_busy", "Native input definitely had no effect.")
	}
	result, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSimplifiedAdmissionAndCanonicalProjection(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "canonical")
	conditions := []struct {
		status, priority, disposition, mode string
		support                             NativeSupport
	}{
		{"idle", "normal", "queued", "live", NativeSupport{Start: true}},
		{"busy", "normal", "queued", "deferred", NativeSupport{Start: true, Queue: true}},
		{"busy", "priority", "queued", "live", NativeSupport{Steer: true}},
		{"unavailable", "priority", "queued", "deferred", NativeSupport{Start: true, Steer: true}},
		{"unknown", "normal", "queued", "deferred", NativeSupport{Start: true}},
	}
	for index, condition := range conditions {
		simplifiedStatus(t, room, agent, condition.status, condition.support)
		result := simplifiedSend(t, room, agent.Member.ID, fmt.Sprintf("condition-%d", index), condition.priority, "")
		if len(result.Deliveries) != 1 || len(result.RecipientResults) != 1 {
			t.Fatalf("result %#v", result)
		}
		recipient := result.RecipientResults[0]
		if recipient.Disposition != condition.disposition || recipient.Recipient.Status != condition.status {
			t.Fatalf("condition %#v -> %#v", condition, recipient)
		}
		var mode string
		if err := room.store.DB().QueryRow("SELECT dispatch_mode FROM deliveries WHERE delivery_id=?", result.Deliveries[0].ID).Scan(&mode); err != nil || mode != condition.mode {
			t.Fatalf("mode %q, %v", mode, err)
		}
	}
	simplifiedStatus(t, room, agent, "busy", NativeSupport{Steer: true})
	pause, err := room.repo.ManagedFence(room.ctx, ManagedServiceActor{Actor: room.actor}, agent.Member.ID, ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause"})
	if err != nil {
		t.Fatal(err)
	}
	queued := simplifiedSend(t, room, agent.Member.ID, "paused", "priority", "")
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Status != "busy" || !member.DeliveryPaused {
		t.Fatalf("busy paused %#v, %v", member, err)
	}
	if queued.RecipientResults[0].Reason.Code != "delivery_paused" {
		t.Fatalf("reason %#v", queued)
	}
	replay, err := room.repo.ManagedFence(room.ctx, ManagedServiceActor{Actor: room.actor}, agent.Member.ID, ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause"})
	if err != nil || !replay.Replayed || replay.Fence.Revision != pause.Fence.Revision {
		t.Fatalf("Pause replay %#v, %v", replay, err)
	}
	delivery, err := room.repo.GetDelivery(room.ctx, queued.Deliveries[0].ID)
	if err != nil || delivery.State != DeliveryPending {
		t.Fatalf("post Pause replay %#v, %v", delivery, err)
	}
	snapshot, err := room.repo.ReadDurableSnapshot(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, projected := range snapshot.Members {
		if projected.ID == member.ID && !reflect.DeepEqual(projected, member) {
			t.Fatalf("snapshot %#v != %#v", projected, member)
		}
	}
	registration, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(registration)
	live, err := room.repo.CaptureLive(room.ctx, registration)
	if err != nil {
		t.Fatal(err)
	}
	memberJSON, _ := json.Marshal(member)
	for _, projected := range live.Members {
		if projected.MemberID == member.ID {
			liveJSON, _ := json.Marshal(projected)
			if string(liveJSON) != string(memberJSON) {
				t.Fatalf("live %s != %s", liveJSON, memberJSON)
			}
			if strings.Contains(string(liveJSON), "native_support") || strings.Contains(string(liveJSON), "methods") {
				t.Fatalf("private support leaked: %s", liveJSON)
			}
		}
	}
	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	offline := simplifiedSend(t, room, agent.Member.ID, "offline", "priority", "")
	if offline.RecipientResults[0].Recipient.Status != "offline" || offline.RecipientResults[0].Disposition != "queued" {
		t.Fatalf("offline %#v", offline)
	}
}

func TestSimplifiedWholeBacklogSnapshotAndInputBudget(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Limits: Limits{MaxPendingDeliveriesPerRecipient: 256, MaxExecutingDeliveriesPerProject: 1}, RateLimits: RateLimits{CreateActorBurst: 256, CreateProjectBurst: 256}})
	agent := mustAttachAgent(t, room, "whole-backlog")
	simplifiedStatus(t, room, agent, "busy", NativeSupport{Start: true})
	var originals []Message
	for index := 0; index < 105; index++ {
		room.clock.Advance(time.Microsecond)
		result := simplifiedSend(t, room, agent.Member.ID, fmt.Sprintf("backlog-%03d", index), "normal", "")
		originals = append(originals, result.Message)
	}
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
	input := simplifiedStart(t, room, agent, "whole", "backlog", "")
	if input.DeliveryCount != 105 || input.Priority != "normal" {
		t.Fatalf("input %#v", input)
	}
	later := simplifiedSend(t, room, agent.Member.ID, "later", "priority", "")
	replay, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "whole", Kind: "backlog"})
	if err != nil || !replay.Replayed || replay.Input.ID != input.ID {
		t.Fatalf("start replay %#v, %v", replay, err)
	}
	if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "overlap", Kind: "backlog"}); !errors.Is(err, ErrInputBusy) {
		t.Fatalf("overlap %v", err)
	}
	var combined []DeliveryInputMessage
	var after int64
	for {
		page, err := room.repo.ListDeliveryInputMessages(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, after, 37)
		if err != nil {
			t.Fatal(err)
		}
		combined = append(combined, page.Messages...)
		if page.NextAfterIndex == nil {
			break
		}
		after = *page.NextAfterIndex
	}
	if len(combined) != len(originals) {
		t.Fatalf("snapshot size %d", len(combined))
	}
	for index, item := range combined {
		if item.Index != int64(index+1) || !reflect.DeepEqual(item.Message, originals[index]) {
			t.Fatalf("message[%d] %#v != %#v", index, item.Message, originals[index])
		}
	}
	// A later publication cannot change the receipt boundary captured at start.
	simplifiedStatus(t, room, agent, "unknown", NativeSupport{})
	receipt := simplifiedFinish(t, room, agent, input, "succeeded", "accepted")
	if len(receipt.Input.Receipt.Deliveries) != 105 {
		t.Fatalf("receipt %#v", receipt)
	}
	proof, err := json.Marshal(receipt.Input.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM deliveries WHERE current_input_id=? AND result_json=?", 105, input.ID, string(proof))
	delivery, err := room.repo.GetDelivery(room.ctx, later.Deliveries[0].ID)
	if err != nil || delivery.State != DeliveryPending {
		t.Fatalf("later arrival %#v, %v", delivery, err)
	}
	if _, err := room.repo.ListDeliveryInputMessages(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, 0, 10); !errors.Is(err, ErrInputClosed) {
		t.Fatalf("finished page %v", err)
	}
}

func TestSimplifiedDeferredReceiptReplayAfterNewOwnership(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "handback")
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
	send := simplifiedSend(t, room, agent.Member.ID, "first", "normal", "")
	old := simplifiedStart(t, room, agent, "start-1", "live", send.Deliveries[0].ID)
	assertion := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "deferred", Boundary: "no_input_effect", Reason: reason("native_busy", "Native input rejected without effect.")}
	handback, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), old.ID, assertion)
	if err != nil || handback.Input.Receipt.Deliveries[0].State != DeliveryPending {
		t.Fatalf("handback %#v, %v", handback, err)
	}
	newer := simplifiedStart(t, room, agent, "start-2", "backlog", "")
	replay, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), old.ID, assertion)
	if err != nil || !replay.Replayed || !reflect.DeepEqual(replay.Input.Receipt, handback.Input.Receipt) {
		t.Fatalf("receipt replay %#v, %v", replay, err)
	}
	delivery, err := room.repo.GetDelivery(room.ctx, send.Deliveries[0].ID)
	if err != nil || delivery.State != DeliveryExecuting || delivery.Revision != 4 {
		t.Fatalf("new ownership mutated %#v, %v", delivery, err)
	}
	conflicting := assertion
	conflicting.Reason = reason("native_other", "Different proof.")
	if _, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), old.ID, conflicting); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflicting proof %v", err)
	}
	simplifiedFinish(t, room, agent, newer, "succeeded", "accepted")
}

func TestSimplifiedPauseGenerationAndClearReplay(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "pause-generation")
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
	oldSend := simplifiedSend(t, room, agent.Member.ID, "old", "normal", "")
	input := simplifiedStart(t, room, agent, "old-input", "live", oldSend.Deliveries[0].ID)
	authority := ManagedServiceActor{Actor: room.actor}
	pause, err := room.repo.ManagedFence(room.ctx, authority, agent.Member.ID, ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause"})
	if err != nil {
		t.Fatal(err)
	}
	postPause := simplifiedSend(t, room, agent.Member.ID, "post-pause", "normal", "")
	if _, err := room.repo.ManagedRelease(room.ctx, authority, agent.Member.ID, ManagedFenceRequest{ExpectedRevision: pause.Fence.Revision, OperationToken: "pause"}); err != nil {
		t.Fatal(err)
	}
	assertion := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "deferred", Boundary: "no_input_effect", Reason: reason("native_busy", "Definite no input effect.")}
	finished, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, assertion)
	if err != nil || finished.Input.Receipt.Outcome != "failed" || finished.Input.Receipt.Reason.Code != "superseded_by_pause" {
		t.Fatalf("Pause supersession %#v, %v", finished, err)
	}
	replay, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, assertion)
	if err != nil || !replay.Replayed || !reflect.DeepEqual(replay.Input.Receipt, finished.Input.Receipt) {
		t.Fatalf("transformed replay %#v, %v", replay, err)
	}
	retained, err := room.repo.GetDelivery(room.ctx, postPause.Deliveries[0].ID)
	if err != nil || retained.State != DeliveryPending {
		t.Fatalf("post-Pause %#v, %v", retained, err)
	}
	cleared, err := room.repo.ClearQueue(room.ctx, room.actor, agent.Member.ID, "clear")
	if err != nil || cleared.CancelledCount != 1 {
		t.Fatalf("clear %#v, %v", cleared, err)
	}
	arrival := simplifiedSend(t, room, agent.Member.ID, "after-clear", "normal", "")
	clearReplay, err := room.repo.ClearQueue(room.ctx, room.actor, agent.Member.ID, "clear")
	if err != nil || !clearReplay.Replayed || !reflect.DeepEqual(clearReplay.CancelledDeliveryIDs, cleared.CancelledDeliveryIDs) {
		t.Fatalf("clear replay %#v, %v", clearReplay, err)
	}
	retained, err = room.repo.GetDelivery(room.ctx, arrival.Deliveries[0].ID)
	if err != nil || retained.State != DeliveryPending {
		t.Fatalf("clear replay erased new arrival %#v, %v", retained, err)
	}
	var generation int64
	if err := room.store.DB().QueryRow("SELECT pause_generation FROM managed_delivery_fences WHERE member_id=?", agent.Member.ID).Scan(&generation); err != nil || generation != 1 {
		t.Fatalf("generation %d, %v", generation, err)
	}
}

func TestSimplifiedInputLossResolvesWholeBatch(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "loss")
	simplifiedStatus(t, room, agent, "busy", NativeSupport{Start: true})
	for i := 0; i < 3; i++ {
		simplifiedSend(t, room, agent.Member.ID, fmt.Sprintf("lost-%d", i), "normal", "")
	}
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
	input := simplifiedStart(t, room, agent, "lost-input", "backlog", "")
	pending := simplifiedSend(t, room, agent.Member.ID, "surviving-pending", "normal", "")
	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	var state, raw string
	if err := room.store.DB().QueryRow("SELECT state,receipt_json FROM delivery_inputs WHERE input_id=?", input.ID).Scan(&state, &raw); err != nil {
		t.Fatal(err)
	}
	var receipt InputReceipt
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		t.Fatal(err)
	}
	if state != "finished" || receipt.Outcome != "outcome_unknown" || len(receipt.Deliveries) != 3 {
		t.Fatalf("loss %s %#v", state, receipt)
	}
	for _, delivery := range receipt.Deliveries {
		if delivery.State != DeliveryOutcomeUnknown {
			t.Fatalf("partial loss %#v", receipt)
		}
	}
	delivery, err := room.repo.GetDelivery(room.ctx, pending.Deliveries[0].ID)
	if err != nil || delivery.State != DeliveryPending {
		t.Fatalf("pending loss %#v, %v", delivery, err)
	}
	restored := mustAttachAgent(t, room, "loss")
	if restored.Member.ID != agent.Member.ID {
		t.Fatal("identity changed")
	}
	simplifiedStatus(t, room, restored, "idle", NativeSupport{Start: true})
	next := simplifiedStart(t, room, restored, "remaining", "backlog", "")
	if next.DeliveryCount != 1 {
		t.Fatalf("replayed unknown %#v", next)
	}
}

func TestSimplifiedConsumedInputAndPersistentDeliveryWatermark(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "delete-input")
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "delete-channel", "Delete", "")
	if err != nil {
		t.Fatal(err)
	}
	simplifiedStatus(t, room, agent, "busy", NativeSupport{Start: true})
	surviving := simplifiedSend(t, room, agent.Member.ID, "survive", "normal", "")
	deleted := simplifiedSend(t, room, agent.Member.ID, "erase", "normal", channel.ID)
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
	input := simplifiedStart(t, room, agent, "mixed", "backlog", "")
	assertion := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted"}
	if _, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, assertion); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.GetMessage(room.ctx, deleted.Message.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted content %v", err)
	}
	delivery, err := room.repo.GetDelivery(room.ctx, surviving.Deliveries[0].ID)
	if err != nil || delivery.State != DeliverySucceeded {
		t.Fatalf("surviving proof %#v, %v", delivery, err)
	}
	if _, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, assertion); !errors.Is(err, ErrInputConsumed) {
		t.Fatalf("late finish %v", err)
	}
	if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "mixed", Kind: "backlog"}); !errors.Is(err, ErrInputConsumed) {
		t.Fatalf("late start %v", err)
	}
	if _, err := room.repo.ListDeliveryInputMessages(room.ctx, ActorFromSession(agent.Issued.Session), input.ID, 0, 10); !errors.Is(err, ErrInputConsumed) {
		t.Fatalf("late pages %v", err)
	}
	page, err := room.repo.ListDeliveries(room.ctx, DeliveryFilter{AfterCreationSequence: deleted.Deliveries[0].CreationSequence})
	if err != nil || page.ThroughCreationSequence < deleted.Deliveries[0].CreationSequence {
		t.Fatalf("watermark %#v, %v", page, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM delivery_input_deliveries WHERE input_id=?", 0, input.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM delivery_inputs WHERE input_id=? AND state='consumed' AND original_assertion_json IS NULL AND receipt_json IS NULL AND kind IS NULL", 1, input.ID)
}

func TestSimplifiedSendDeadlineAndLateReceipt(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "deadline")
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
	unstarted := simplifiedSend(t, room, agent.Member.ID, "deadline-unstarted", "normal", "")
	result, err := room.repo.WaitSendMessage(room.ctx, room.actor, unstarted, time.Nanosecond)
	if err != nil || result.RecipientResults[0].Disposition != "queued" {
		t.Fatalf("deadline %#v, %v", result, err)
	}
	if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "late-live", Kind: "live", DeliveryID: unstarted.Deliveries[0].ID, ExpectedRevision: 1}); !errors.Is(err, ErrInputNotReady) {
		t.Fatalf("deadline live %v", err)
	}
	if _, err := room.repo.ClearQueue(room.ctx, room.actor, agent.Member.ID, "clear-expired-live"); err != nil {
		t.Fatal(err)
	}
	executing := simplifiedSend(t, room, agent.Member.ID, "deadline-executing", "normal", "")
	input := simplifiedStart(t, room, agent, "executing", "live", executing.Deliveries[0].ID)
	timed, err := room.repo.WaitSendMessage(room.ctx, room.actor, executing, time.Nanosecond)
	if err != nil || timed.RecipientResults[0].Disposition != "awaiting_receipt" {
		t.Fatalf("executing deadline %#v, %v", timed, err)
	}
	simplifiedFinish(t, room, agent, input, "succeeded", "accepted")
	replay, err := room.repo.SendMessage(room.ctx, room.actor, SendMessageRequest{IdempotencyKey: "deadline-executing", ChannelID: room.boot.Global.ID, RecipientIDs: []string{agent.Member.ID}, Priority: "normal", ContentFormat: "text/plain", ContentText: "deadline-executing"})
	if err != nil || !replay.Replayed || replay.RecipientResults[0].Disposition != "accepted" {
		t.Fatalf("admission replay %#v, %v", replay, err)
	}
}

func TestSimplifiedClearAndStartSerialize(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "clear-start")
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true})
	send := simplifiedSend(t, room, agent.Member.ID, "contended", "normal", "")
	barrier := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(2)
	var started StartDeliveryInputResult
	var startErr, clearErr error
	var clear ClearQueueResult
	go func() {
		defer wait.Done()
		<-barrier
		started, startErr = room.repo.StartDeliveryInput(context.Background(), ActorFromSession(agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "start", Kind: "live", DeliveryID: send.Deliveries[0].ID, ExpectedRevision: 1})
	}()
	go func() {
		defer wait.Done()
		<-barrier
		clear, clearErr = room.repo.ClearQueue(context.Background(), room.actor, agent.Member.ID, "clear")
	}()
	close(barrier)
	wait.Wait()
	if clearErr != nil {
		t.Fatal(clearErr)
	}
	if startErr == nil {
		if clear.CancelledCount != 0 || clear.ExcludedExecutingCount != 1 || started.Input == nil {
			t.Fatalf("start won %#v %#v", started, clear)
		}
	} else {
		if !errors.Is(startErr, ErrStaleRevision) || clear.CancelledCount != 1 {
			t.Fatalf("clear won %v %#v", startErr, clear)
		}
	}
}

func TestSimplifiedManagedOwnerSurvivesMCPLoss(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	member, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "owned"}, "Owned", "")
	if err != nil {
		t.Fatal(err)
	}
	claimRequest := ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "fixture/local", Value: "owned"}, DisplayName: "Owned", BindingID: "binding-1", AcquisitionID: "acquire-1"}
	claim, err := room.repo.ClaimManagedControl(room.ctx, manager, claimRequest)
	if err != nil {
		t.Fatal(err)
	}
	manager.BindingID, manager.AcquisitionID, manager.OwnershipRevision = claim.Owner.BindingID, claim.Owner.AcquisitionID, claim.Owner.Revision
	request := AgentSessionRequest{Subject: AgentSubject{Namespace: "fixture/local", Value: "owned"}, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1"}
	if _, err := room.attachAgent(request); !errors.Is(err, ErrManagedOwned) {
		t.Fatalf("BYOC owner bypass %v", err)
	}
	request.ManagedOwner = &manager
	managed, err := room.attachAgent(request)
	if err != nil {
		t.Fatal(err)
	}
	if managed.Member.ControlMode != "managed" {
		t.Fatalf("mode %#v", managed.Member)
	}
	if _, err := room.repo.CloseSession(room.ctx, managed.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	request.ManagedOwner = nil
	if _, err := room.attachAgent(request); !errors.Is(err, ErrManagedOwned) {
		t.Fatalf("MCP loss released writer %v", err)
	}
	if _, err := room.repo.ReleaseManagedControl(room.ctx, manager, ManagedControlReleaseRequest{MemberID: member.ID, Owner: *claim.Owner}); err != nil {
		t.Fatal(err)
	}
	// P3: a released managed member was never opted in, so BYOC reattach is
	// refused until an explicit join.
	if _, err := room.attachAgent(request); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("released managed member reattached without a join: %v", err)
	}
	join := JoinRequest{Subject: request.Subject, DisplayName: request.DisplayName, AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion, IdempotencyKey: "handoff-join"}
	if joined, err := room.repo.EnrollAgent(room.ctx, join); err != nil || joined.Outcome != JoinEnrolled {
		t.Fatalf("handoff join %#v, %v", joined, err)
	}
	byoc, err := room.attachAgent(request)
	if err != nil || byoc.Member.ID != member.ID || byoc.Member.ControlMode != "byoc" {
		t.Fatalf("handoff %#v, %v", byoc, err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, member.ID); err != nil {
		t.Fatal(err)
	}
	// Dismissal is final: reattach is refused, and a fresh join is refused
	// until the room allows rejoin, which then creates a new member.
	if _, err := room.attachAgent(request); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("reattach revived a dismissed member: %v", err)
	}
	join.IdempotencyKey = "rejoin-refused"
	if joined, err := room.repo.EnrollAgent(room.ctx, join); err != nil || joined.Outcome != JoinRefusedDismissed {
		t.Fatalf("rejoin with rejoin off %#v, %v", joined, err)
	}
	enableDismissedRejoin(t, room)
	join.IdempotencyKey = "rejoin-allowed"
	if joined, err := room.repo.EnrollAgent(room.ctx, join); err != nil || joined.Outcome != JoinEnrolled || joined.Member.ID == member.ID {
		t.Fatalf("rejoin with rejoin on %#v, %v", joined, err)
	}
	replacement, err := room.attachAgent(request)
	if err != nil || replacement.Member.ID == member.ID || replacement.Member.Membership != MemberActive {
		t.Fatalf("replacement attach %#v, %v", replacement, err)
	}
	if _, err := room.repo.LookupSession(room.ctx, byoc.Issued.Handle); err == nil {
		t.Fatal("old handle revived")
	}
}

func TestManagedControlReleaseOlderClaimByCurrentGeneration(t *testing.T) {
	room := newRoomFixture(t)
	old := installManagedServiceFixture(t, room)
	member, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "generation-owner"}, "Owned", "")
	if err != nil {
		t.Fatal(err)
	}
	claimRequest := ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "fixture/local", Value: "generation-owner"}, DisplayName: "Owned", BindingID: "binding-1", AcquisitionID: "acquire-1"}
	claim, err := room.repo.ClaimManagedControl(room.ctx, old, claimRequest)
	if err != nil {
		t.Fatal(err)
	}
	releaseRequest := ManagedControlReleaseRequest{MemberID: member.ID, Owner: *claim.Owner}
	current := old
	current.SessionID = mustGenerateID(t, "ses")
	current.EnablementRevision = 2
	now := room.clock.Now().UnixMicro()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{"UPDATE plugin_enablements SET revision=2 WHERE service_id=?", []any{old.ServiceID}},
		{`INSERT INTO plugin_service_sessions(session_id, service_id, enablement_revision, server_instance_id, status, issued_at_us, last_renewed_at_us, expires_at_us) VALUES(?,?,2,'instance-a','active',?,?,?)`, []any{current.SessionID, old.ServiceID, now, now, room.clock.Now().Add(time.Minute).UnixMicro()}},
		{"UPDATE plugin_service_current_sessions SET session_id=? WHERE service_id=?", []any{current.SessionID, old.ServiceID}},
	} {
		if _, err := room.store.DB().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := room.repo.ReleaseManagedControl(room.ctx, old, releaseRequest); !errors.Is(err, ErrBridgeServiceFence) {
		t.Fatalf("stale manager release = %v", err)
	}
	claimRequest.AcquisitionID = "acquire-2"
	if _, err := room.repo.ClaimManagedControl(room.ctx, current, claimRequest); !errors.Is(err, ErrConflict) {
		t.Fatalf("new generation took over without verified release = %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := room.repo.ReleaseManagedControl(room.ctx, current, releaseRequest); err != nil {
			t.Fatalf("current manager release/replay = %v", err)
		}
	}
	claimRequest.ExpectedRevision = claim.Owner.Revision
	if _, err := room.repo.ClaimManagedControl(room.ctx, current, claimRequest); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReleaseManagedControl(room.ctx, old, releaseRequest); !errors.Is(err, ErrBridgeServiceFence) {
		t.Fatalf("stale manager released newer claim = %v", err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM agent_control_owners WHERE member_id=? AND control_mode='managed' AND owner_enablement_revision=2", 1, member.ID)
}

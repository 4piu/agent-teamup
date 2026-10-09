package chat

import (
	"errors"
	"testing"
	"time"
)

func installManagedServiceFixture(t *testing.T, room *roomFixture) ManagedServiceActor {
	t.Helper()
	serviceID, sessionID := mustGenerateID(t, "svc"), mustGenerateID(t, "ses")
	now := room.clock.Now().UnixMicro()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO plugin_enablements(plugin_id, component_kind, service_id, enabled,
approved_registration_path, approved_registration_revision, revision, created_at_us, updated_at_us)
VALUES('teamup.session-manager', 'service', ?, 1, '/fixture/plugin.json', 1, 1, ?, ?)`, []any{serviceID, now, now}},
		{`INSERT INTO plugin_service_sessions(session_id, service_id, enablement_revision,
server_instance_id, status, issued_at_us, last_renewed_at_us, expires_at_us)
VALUES(?, ?, 1, 'instance-a', 'active', ?, ?, ?)`, []any{sessionID, serviceID, now, now, room.clock.Now().Add(time.Minute).UnixMicro()}},
		{`INSERT INTO plugin_service_current_sessions(service_id, session_id) VALUES(?, ?)`, []any{serviceID, sessionID}},
	} {
		if _, err := room.store.DB().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	return ManagedServiceActor{SessionID: sessionID, ServerInstanceID: "instance-a",
		ServiceID: serviceID, PluginID: managedServicePluginID, EnablementRevision: 1}
}

func TestManagedFenceCancelsPendingAndKeepsExecuting(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	fixture := newPendingDeliveryFixture(t, room, "managed-fence", nil)
	agent := fixture.agent
	second := sendPendingToAttachedAgent(t, room, agent, "managed-second")
	input := simplifiedStart(t, room, agent, "managed-start", "live", fixture.delivery.ID)
	result, err := room.repo.ManagedFence(room.ctx, actor, agent.Member.ID, ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause-1"})
	if err != nil || result.Fence.State != "fenced" || result.Fence.Revision != 1 || result.CancelledDeliveries != 1 {
		t.Fatalf("fence = %#v, %v", result, err)
	}
	if pending, err := room.repo.GetDelivery(room.ctx, second.ID); err != nil || pending.State != DeliveryCancelled || pending.TerminalCode != "worker_paused" {
		t.Fatalf("cancelled pending = %#v, %v", pending, err)
	}
	if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "cancelled", Kind: "live", DeliveryID: second.ID, ExpectedRevision: 1}); !errors.Is(err, ErrManagedDeliveryFenced) {
		t.Fatalf("cancelled start = %v", err)
	}
	finished, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(agent.Issued.Session), input.ID,
		FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted"})
	if err != nil || finished.Input.Receipt.Outcome != "succeeded" {
		t.Fatalf("executing finish = %#v, %v", finished, err)
	}
	if got, err := room.repo.ManagedFenceStatus(room.ctx, actor, agent.Member.ID); err != nil || got.State != "fenced" || got.Revision != 1 {
		t.Fatalf("status = %#v, %v", got, err)
	}
	events, err := room.repo.ListPublicEvents(room.ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sawFence, sawCancellation bool
	for _, event := range events.Events {
		if event.EventType != "member.delivery_fence.updated" &&
			!(event.EventType == "delivery.cancelled" && event.ResourceID == second.ID) {
			continue
		}
		if event.ActorRole != "service" || event.ActorServiceID != actor.ServiceID ||
			event.ActorMemberID != "" || event.RepresentedMemberID != "" {
			t.Fatalf("manager event attribution = %#v", event)
		}
		if event.EventType == "member.delivery_fence.updated" {
			sawFence = true
		} else {
			sawCancellation = true
		}
	}
	if !sawFence || !sawCancellation {
		t.Fatalf("missing attributed fence/cancellation events: %#v", events.Events)
	}
}

func TestManagedFenceGuardsAdmissionRedeliveryAndStaleCycles(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	failed := newFailedDeliveryFixture(t, room, "managed-redelivery")
	other := mustAttachAgent(t, room, "managed-other")
	mustPublishReadyAgent(t, room, other)
	memberID := failed.agent.Member.ID
	pause := ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause-1"}
	if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, pause); err != nil {
		t.Fatal(err)
	}
	if again, err := room.repo.ManagedFence(room.ctx, actor, memberID, pause); err != nil || !again.Replayed {
		t.Fatalf("replay = %#v, %v", again, err)
	}
	req := SendMessageRequest{IdempotencyKey: "managed-mixed", ChannelID: room.boot.Global.ID,
		RecipientIDs: []string{memberID, other.Member.ID}, ContentFormat: "text/plain", ContentText: "work",
		Priority: "normal"}
	if result, err := room.repo.SendMessage(room.ctx, room.actor, req); err != nil || len(result.Deliveries) != 2 {
		t.Fatalf("mixed queued admission = %#v, %v", result, err)
	}
	if _, err := room.repo.RedeliverDelivery(room.ctx, room.actor, failed.message.ID,
		redeliveryRequest(failed, "managed-redeliver")); err != nil {
		t.Fatalf("redelivery = %v", err)
	}
	release := ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "pause-1"}
	if result, err := room.repo.ManagedRelease(room.ctx, actor, memberID, release); err != nil || result.Fence.State != "released" || result.Fence.Revision != 2 {
		t.Fatalf("release = %#v, %v", result, err)
	}
	if result, err := room.repo.ManagedRelease(room.ctx, actor, memberID, release); err != nil || !result.Replayed {
		t.Fatalf("release replay = %#v, %v", result, err)
	}
	if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, pause); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("old pause after release = %v", err)
	}
	second := ManagedFenceRequest{ExpectedRevision: 2, OperationToken: "pause-2"}
	if result, err := room.repo.ManagedFence(room.ctx, actor, memberID, second); err != nil || result.Fence.Revision != 3 {
		t.Fatalf("second pause = %#v, %v", result, err)
	}
	if _, err := room.repo.ManagedRelease(room.ctx, actor, memberID, release); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("old release after second pause = %v", err)
	}
	if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 3, OperationToken: "pause-3"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlap pause = %v", err)
	}
}

func TestManagedRecoverFenceInvalidatesDelayedRelease(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	agent := mustAttachAgent(t, room, "managed-recovery-before-release")
	memberID := agent.Member.ID
	if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause-original"}); err != nil {
		t.Fatal(err)
	}
	recovery := ManagedFenceRecoveryRequest{ExpectedRevision: 1, OperationToken: "pause-original", RecoveryToken: "pause-recovery"}
	got, err := room.repo.ManagedRecoverFence(room.ctx, actor, memberID, recovery)
	if err != nil || got.Fence.State != "fenced" || got.Fence.Revision != 2 || got.Fence.OperationToken != recovery.RecoveryToken || got.Replayed {
		t.Fatalf("rotate old fence = %#v, %v", got, err)
	}
	if _, err := room.repo.ManagedRelease(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: recovery.OperationToken}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("delayed release after recovery = %v", err)
	}
	if replay, err := room.repo.ManagedRecoverFence(room.ctx, actor, memberID, recovery); err != nil || !replay.Replayed || replay.Fence.Revision != 2 {
		t.Fatalf("lost recovery response replay = %#v, %v", replay, err)
	}
	if _, err := room.repo.ManagedRecoverFence(room.ctx, actor, memberID, ManagedFenceRecoveryRequest{
		ExpectedRevision: 1, OperationToken: "wrong-old-token", RecoveryToken: "another-recovery",
	}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("wrong old token = %v", err)
	}
	if _, err := room.repo.ManagedRecoverFence(room.ctx, actor, memberID, ManagedFenceRecoveryRequest{
		ExpectedRevision: 1, OperationToken: "same-token", RecoveryToken: "same-token",
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("same recovery token = %v", err)
	}
	if _, err := room.repo.ManagedRelease(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 2, OperationToken: recovery.RecoveryToken}); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 3, OperationToken: "later-pause"}); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ManagedRecoverFence(room.ctx, actor, memberID, recovery); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("old recovery after later cycle = %v", err)
	}
}

func TestManagedRecoverFenceAfterReleaseRetainsPending(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	agent := mustAttachAgent(t, room, "managed-recovery-after-release")
	mustPublishReadyAgent(t, room, agent)
	memberID := agent.Member.ID
	if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause-original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ManagedRelease(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "pause-original"}); err != nil {
		t.Fatal(err)
	}
	executing := sendPendingToAttachedAgent(t, room, agent, "managed-recovery-executing")
	simplifiedStart(t, room, agent, "managed-recovery-start", "live", executing.ID)
	pending := sendPendingToAttachedAgent(t, room, agent, "managed-recovery-pending")
	recovery := ManagedFenceRecoveryRequest{ExpectedRevision: 1, OperationToken: "pause-original", RecoveryToken: "pause-recovery"}
	got, err := room.repo.ManagedRecoverFence(room.ctx, actor, memberID, recovery)
	if err != nil || got.Fence.State != "fenced" || got.Fence.Revision != 3 || got.Fence.OperationToken != recovery.RecoveryToken || got.CancelledDeliveries != 0 {
		t.Fatalf("recover released fence = %#v, %v", got, err)
	}
	if cancelled, err := room.repo.GetDelivery(room.ctx, pending.ID); err != nil || cancelled.State != DeliveryPending {
		t.Fatalf("pending after recovery = %#v, %v", cancelled, err)
	}
	if stillExecuting, err := room.repo.GetDelivery(room.ctx, executing.ID); err != nil || stillExecuting.State != DeliveryExecuting {
		t.Fatalf("executing after recovery = %#v, %v", stillExecuting, err)
	}
	if replay, err := room.repo.ManagedRecoverFence(room.ctx, actor, memberID, recovery); err != nil || !replay.Replayed || replay.CancelledDeliveries != 0 {
		t.Fatalf("recovery replay = %#v, %v", replay, err)
	}
}

func TestManagedReleaseAndRecoverCommitOrder(t *testing.T) {
	for iteration := 0; iteration < 20; iteration++ {
		room := newRoomFixture(t)
		actor := installManagedServiceFixture(t, room)
		agent := mustAttachAgent(t, room, "managed-release-recover-race")
		memberID := agent.Member.ID
		if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause-original"}); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		release := make(chan error, 1)
		recover := make(chan error, 1)
		go func() {
			<-start
			_, err := room.repo.ManagedRelease(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "pause-original"})
			release <- err
		}()
		go func() {
			<-start
			_, err := room.repo.ManagedRecoverFence(room.ctx, actor, memberID, ManagedFenceRecoveryRequest{
				ExpectedRevision: 1, OperationToken: "pause-original", RecoveryToken: "pause-recovery",
			})
			recover <- err
		}()
		close(start)
		releaseErr, recoverErr := <-release, <-recover
		if recoverErr != nil || releaseErr != nil && !errors.Is(releaseErr, ErrStaleRevision) {
			t.Fatalf("iteration %d release=%v recover=%v", iteration, releaseErr, recoverErr)
		}
		fence, err := room.repo.ManagedFenceStatus(room.ctx, actor, memberID)
		if err != nil || fence.State != "fenced" || fence.OperationToken != "pause-recovery" || (fence.Revision != 2 && fence.Revision != 3) {
			t.Fatalf("iteration %d unsafe fence=%#v err=%v", iteration, fence, err)
		}
	}
}

func TestManagedFenceRechecksCurrentServiceGeneration(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	agent := mustAttachAgent(t, room, "managed-generation")
	pause := ManagedFenceRequest{OperationToken: "pause-generation"}
	if _, err := room.repo.ManagedFence(room.ctx, actor, agent.Member.ID, pause); err != nil {
		t.Fatal(err)
	}
	other := actor
	other.PluginID = "fixture.bridge"
	if _, err := room.repo.ManagedFence(room.ctx, other, agent.Member.ID, pause); !errors.Is(err, ErrForbidden) {
		t.Fatalf("wrong plugin = %v", err)
	}
	newID := mustGenerateID(t, "ses")
	now := room.clock.Now().UnixMicro()
	if _, err := room.store.DB().Exec(`INSERT INTO plugin_service_sessions(session_id, service_id,
enablement_revision, server_instance_id, status, issued_at_us, last_renewed_at_us, expires_at_us)
VALUES(?, ?, 1, 'instance-a', 'active', ?, ?, ?)`, newID, actor.ServiceID,
		now, now, room.clock.Now().Add(time.Minute).UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_current_sessions SET session_id = ? WHERE service_id = ?`,
		newID, actor.ServiceID); err != nil {
		t.Fatal(err)
	}
	newActor := actor
	newActor.SessionID = newID
	if status, err := room.repo.ManagedFenceStatus(room.ctx, newActor, agent.Member.ID); err != nil || status.State != "fenced" || status.Revision != 1 {
		t.Fatalf("replacement service inspection = %#v, %v", status, err)
	}
	if replay, err := room.repo.ManagedFence(room.ctx, newActor, agent.Member.ID, pause); err != nil || !replay.Replayed {
		t.Fatalf("replacement service replay = %#v, %v", replay, err)
	}
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_sessions SET status = 'revoked', closed_at_us = ?, close_code = 'test'
WHERE session_id = ?`, room.clock.Now().UnixMicro(), actor.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ManagedFence(room.ctx, actor, agent.Member.ID, pause); !errors.Is(err, ErrBridgeServiceFence) {
		t.Fatalf("revoked service = %v", err)
	}
	if released, err := room.repo.ManagedRelease(room.ctx, newActor, agent.Member.ID,
		ManagedFenceRequest{ExpectedRevision: 1, OperationToken: pause.OperationToken}); err != nil || released.Fence.State != "released" {
		t.Fatalf("replacement service release = %#v, %v", released, err)
	}
}

func TestManagedFenceAndStartCommitOrder(t *testing.T) {
	for iteration := 0; iteration < 12; iteration++ {
		room := newRoomFixture(t)
		actor := installManagedServiceFixture(t, room)
		fixture := newPendingDeliveryFixture(t, room, "managed-race", nil)
		start := make(chan error, 1)
		pause := make(chan error, 1)
		gate := make(chan struct{})
		go func() {
			<-gate
			_, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "managed-start-race", Kind: "live", DeliveryID: fixture.delivery.ID, ExpectedRevision: 1})
			start <- err
		}()
		go func() {
			<-gate
			_, err := room.repo.ManagedFence(room.ctx, actor, fixture.agent.Member.ID,
				ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "pause-race"})
			pause <- err
		}()
		close(gate)
		startErr, pauseErr := <-start, <-pause
		if pauseErr != nil {
			t.Fatal(pauseErr)
		}
		delivery, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch delivery.State {
		case DeliveryExecuting:
			if startErr != nil {
				t.Fatalf("executing without start success: %v", startErr)
			}
		case DeliveryCancelled:
			if !errors.Is(startErr, ErrManagedDeliveryFenced) {
				t.Fatalf("cancelled but start result = %v", startErr)
			}
		default:
			t.Fatalf("unexpected final delivery state %s", delivery.State)
		}
	}
}

// claimRegistered registers the claim's binding as a spawn (idempotently, as
// the manager does before any launch) and then claims it.
func claimRegistered(t *testing.T, room *roomFixture, actor ManagedServiceActor, request ManagedControlClaimRequest) (ManagedControlResult, error) {
	t.Helper()
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, BindingRegistrationRequest{
		Mode: BindingRegisterNew, BindingID: request.BindingID, Origin: "spawn", CommandID: "cmd-" + request.BindingID,
	}); err != nil {
		return ManagedControlResult{}, err
	}
	return room.repo.ClaimManagedControl(room.ctx, actor, request)
}

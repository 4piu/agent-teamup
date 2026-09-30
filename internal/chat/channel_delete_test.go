package chat

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type fixtureDeleteGuard struct {
	validated bool
	committed bool
	released  bool
	err       error
}

func (g *fixtureDeleteGuard) Validate(context.Context) error { g.validated = true; return nil }
func (g *fixtureDeleteGuard) Commit(context.Context) error   { g.committed = true; return g.err }
func (g *fixtureDeleteGuard) Release()                       { g.released = true }

func TestDeleteChannelWipesLocalHistoryAndConsumesCreateKey(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "delete-create", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "delete-message", []string{room.boot.Human.ID})
	request.ChannelID = channel.ID
	deleted := mustSend(t, room, request)
	other := basicMessageRequest(room, "other-message", []string{room.boot.Human.ID})
	other.ReplyToMessageID = deleted.Message.ID
	retained := mustSend(t, room, other)

	before := queryCount(t, room.store.DB(), "SELECT coalesce(max(sequence), 0) FROM durable_events")
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.GetChannel(room.ctx, channel.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted channel lookup: %v", err)
	}
	if _, err := room.repo.GetMessage(room.ctx, deleted.Message.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted message lookup: %v", err)
	}
	message, err := room.repo.GetMessage(room.ctx, retained.Message.ID)
	if err != nil || message.ReplyToMessageID != "" {
		t.Fatalf("retained reply = %#v, %v", message, err)
	}
	if _, err := room.repo.CreateChannel(room.ctx, room.actor, "delete-create", "engineering", ""); !errors.Is(err, ErrChannelDeleted) {
		t.Fatalf("late create retry: %v", err)
	}
	if _, err := room.repo.CreateChannel(room.ctx, room.actor, "delete-create", "different", ""); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed late create retry: %v", err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE channel_id = ?", 0, channel.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM idempotency_records WHERE result_message_id = ?", 0, deleted.Message.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE affected_entity_id = ?", 1, channel.ID)
	if after := queryCount(t, room.store.DB(), "SELECT coalesce(max(sequence), 0) FROM durable_events"); after <= before {
		t.Fatalf("event high water did not advance: before=%d after=%d", before, after)
	}
	events, err := room.repo.ListPublicEvents(room.ctx, int64(before), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events.Events) != 1 || events.Events[0].EventType != "channel.deleted" ||
		events.Events[0].ResourceID != channel.ID || events.ThroughSequence <= int64(before) {
		t.Fatalf("public delete invalidation = %#v", events)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

func TestDeleteChannelRequiresOwnerCurrentRevisionAndNonGlobal(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "delete-auth", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, Actor{}, channel.ID, channel.Revision, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unauthorized delete: %v", err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, room.boot.Global.ID, room.boot.Global.Revision, nil); !errors.Is(err, ErrGlobalChannel) {
		t.Fatalf("global delete: %v", err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision+1, nil); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale delete: %v", err)
	}
	if err := room.repo.DeleteChannel(context.Background(), room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteChannelFencesAdmissionsAndInvokesBridgeGuard(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "guard-create", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "guard-message", []string{room.boot.Human.ID})
	request.ChannelID = channel.ID
	accepted := mustSend(t, room, request)
	guard := &fixtureDeleteGuard{}
	barrier := func(_ context.Context, gotChannelID string, lastSeq int64, ids []string) (ChannelDeleteGuard, error) {
		if gotChannelID != channel.ID || lastSeq != accepted.Message.AcceptedSequence || len(ids) != 1 || ids[0] != accepted.Message.ID {
			t.Fatalf("bridge barrier target = %q, %d, %v", gotChannelID, lastSeq, ids)
		}
		newRequest := request
		newRequest.IdempotencyKey = "guard-blocked"
		if _, err := room.repo.SendMessage(room.ctx, room.actor, newRequest); !errors.Is(err, ErrChannelBusy) {
			t.Fatalf("send during deletion: %v", err)
		}
		return guard, nil
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, barrier); err != nil {
		t.Fatal(err)
	}
	if !guard.validated || !guard.committed || !guard.released {
		t.Fatalf("bridge guard validate/commit/release = %v/%v/%v", guard.validated, guard.committed, guard.released)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE channel_id = ?", 0, channel.ID)
}

func TestDeleteChannelBridgeBusyAndPostCommitFailure(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "bridge-busy", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision,
		func(context.Context, string, int64, []string) (ChannelDeleteGuard, error) {
			return nil, ErrChannelBusy
		}); !errors.Is(err, ErrChannelBusy) {
		t.Fatalf("bridge busy: %v", err)
	}
	if _, err := room.repo.GetChannel(room.ctx, channel.ID); err != nil {
		t.Fatalf("busy delete changed channel: %v", err)
	}
	guard := &fixtureDeleteGuard{err: errors.New("fixture purge failure")}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision,
		func(context.Context, string, int64, []string) (ChannelDeleteGuard, error) {
			return guard, nil
		}); !errors.Is(err, ErrChannelCleanupPending) {
		t.Fatalf("post-commit cleanup failure: %v", err)
	}
	if !guard.committed || !guard.released {
		t.Fatalf("failed guard commit/release = %v/%v", guard.committed, guard.released)
	}
	if _, err := room.repo.GetChannel(room.ctx, channel.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("post-commit channel should be gone: %v", err)
	}
}

func TestDeleteChannelWipesBridgeAttribution(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "bridge-source-create", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	bridge := installBridgeServiceFixture(t, room)
	request := basicMessageRequest(room, "bridge-source-message", []string{room.boot.Human.ID})
	request.ChannelID = channel.ID
	accepted, err := room.repo.SendBridgeMessage(room.ctx, bridge,
		BridgeSource{ExternalSystem: "discord", ExternalActorRef: "owner-123"}, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_bridge_sources WHERE message_id = ?", 0, accepted.Message.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM bridge_message_idempotency WHERE result_message_id = ?", 0, accepted.Message.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM bridge_event_attribution WHERE event_sequence = ?", 0, accepted.Message.AcceptedSequence)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

func TestDeleteChannelWaitsForExecutingAndCancelsPending(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "wait-create", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "delete-wait-agent")
	mustAdvertiseMethod(t, room, agent, "fixture/queue", json.RawMessage(`{}`), maxMethodArguments)
	send := func(key string) SendMessageResult {
		request := basicMessageRequest(room, key, []string{agent.Member.ID})
		request.ChannelID = channel.ID
		request.Method = DeliveryMethod{ID: "fixture/queue", ContractVersion: 1, Arguments: json.RawMessage(`{}`)}
		return mustSend(t, room, request)
	}
	first := send("delete-executing")
	second := send("delete-pending")
	room.repo.mu.Lock()
	room.repo.executionContracts[second.Deliveries[0].ID] = executionContract{}
	room.repo.mu.Unlock()
	if _, err := room.repo.StartDelivery(room.ctx, agent.Issued.Handle, first.Deliveries[0].ID,
		StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		result <- room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil)
	}()
	deadline := time.After(time.Second)
	for {
		room.repo.mu.Lock()
		_, fenced := room.repo.deletingChannels[channel.ID]
		room.repo.mu.Unlock()
		if fenced {
			break
		}
		select {
		case <-deadline:
			t.Fatal("channel deletion did not install fence")
		case <-time.After(time.Millisecond):
		}
	}
	if _, err := room.repo.StartDelivery(room.ctx, agent.Issued.Handle, second.Deliveries[0].ID,
		StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrChannelBusy) {
		t.Fatalf("pending delivery start during delete: %v", err)
	}
	if _, err := room.repo.FinishDelivery(room.ctx, agent.Issued.Handle, first.Deliveries[0].ID,
		FinishDeliveryRequest{ExpectedRevision: 2, Outcome: DeliverySucceeded, Code: "queued", Summary: "queued"}); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM deliveries WHERE message_id IN (?, ?)", 0, first.Message.ID, second.Message.ID)
	room.repo.mu.Lock()
	_, staleContract := room.repo.executionContracts[second.Deliveries[0].ID]
	room.repo.mu.Unlock()
	if staleContract {
		t.Fatal("deleted delivery retained in-memory execution contract")
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

func TestDeleteChannelEventFaultRollsBackAndReleasesFence(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "fault-create", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "fault-message", []string{room.boot.Human.ID})
	request.ChannelID = channel.ID
	message := mustSend(t, room, request)
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_delete_event
BEFORE INSERT ON durable_events WHEN NEW.event_type = 'channel.deleted'
BEGIN SELECT RAISE(ABORT, 'fixture delete fault'); END`); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err == nil {
		t.Fatal("delete unexpectedly committed despite event fault")
	}
	if _, err := room.repo.GetMessage(room.ctx, message.Message.ID); err != nil {
		t.Fatalf("event fault removed message: %v", err)
	}
	room.repo.mu.Lock()
	_, fenced := room.repo.deletingChannels[channel.ID]
	room.repo.mu.Unlock()
	if fenced {
		t.Fatal("event fault left admission fence")
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
	if _, err := room.store.DB().Exec("DROP TRIGGER fail_delete_event"); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
}

func TestDeleteChannelCancelledWaitLeavesChannelAndReleasesFence(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "cancel-wait", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "delete-cancel-agent")
	mustAdvertiseMethod(t, room, agent, "fixture/queue", json.RawMessage(`{}`), maxMethodArguments)
	request := basicMessageRequest(room, "cancel-executing", []string{agent.Member.ID})
	request.ChannelID = channel.ID
	request.Method = DeliveryMethod{ID: "fixture/queue", ContractVersion: 1, Arguments: json.RawMessage(`{}`)}
	accepted := mustSend(t, room, request)
	if _, err := room.repo.StartDelivery(room.ctx, agent.Issued.Handle,
		accepted.Deliveries[0].ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(room.ctx, 5*time.Millisecond)
	defer cancel()
	if err := room.repo.DeleteChannel(ctx, room.actor, channel.ID, channel.Revision, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled wait: %v", err)
	}
	if _, err := room.repo.GetChannel(room.ctx, channel.ID); err != nil {
		t.Fatalf("cancelled wait deleted channel: %v", err)
	}
	room.repo.mu.Lock()
	_, fenced := room.repo.deletingChannels[channel.ID]
	room.repo.mu.Unlock()
	if fenced {
		t.Fatal("cancelled wait left channel fenced")
	}
	if _, err := room.repo.FinishDelivery(room.ctx, agent.Issued.Handle, accepted.Deliveries[0].ID,
		FinishDeliveryRequest{ExpectedRevision: 2, Outcome: DeliverySucceeded, Code: "queued", Summary: "queued"}); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatalf("delete retry after cancelled wait: %v", err)
	}
}

package chat

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/session"
)

type fixtureDeleteGuard struct {
	validated bool
	committed bool
	released  bool
	err       error
}

func TestDeleteFloorSurvivesRepositoryRestartAndExpiresCursor(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "floor-restart-key", "floor-restart", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "floor-message", []string{room.boot.Human.ID})
	request.ChannelID = channel.Channel.ID
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := room.store.DB().QueryRow(`SELECT next-1 FROM project_sequence`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.Channel.ID, channel.Channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room)
	room.repo.BeginDrain()
	manager, err := session.NewManager("restart-instance", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := New(context.Background(), room.store, manager, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restarted.BeginDrain() })
	if _, err := restarted.ListPublicEvents(context.Background(), EventViewer{}, before-1, 100); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("cursor after restart error = %v", err)
	}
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
	waitChannelPurge(t, room)
	if _, err := room.repo.GetChannel(room.ctx, EventViewer{}, channel.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted channel lookup: %v", err)
	}
	if _, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, deleted.Message.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted message lookup: %v", err)
	}
	message, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, retained.Message.ID)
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
	if _, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, deleted.Message.AcceptedSequence-1, 10); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("pre-deletion cursor error = %v", err)
	}
	floor := queryCount(t, room.store.DB(), "SELECT floor FROM project_sequence")
	if int64(floor) < deleted.Message.AcceptedSequence {
		t.Fatalf("delete floor %d precedes deleted message %d", floor, deleted.Message.AcceptedSequence)
	}
	events, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, int64(before), 10)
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
	waitChannelPurge(t, room)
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
	barrier := func(_ context.Context, gotChannelID string, lastSeq int64) (ChannelDeleteGuard, error) {
		if gotChannelID != channel.ID || lastSeq != accepted.Message.AcceptedSequence {
			t.Fatalf("bridge barrier target = %q, %d", gotChannelID, lastSeq)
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
	waitChannelPurge(t, room)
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
		func(context.Context, string, int64) (ChannelDeleteGuard, error) {
			return nil, ErrChannelBusy
		}); !errors.Is(err, ErrChannelBusy) {
		t.Fatalf("bridge busy: %v", err)
	}
	if _, err := room.repo.GetChannel(room.ctx, EventViewer{}, channel.ID); err != nil {
		t.Fatalf("busy delete changed channel: %v", err)
	}
	guard := &fixtureDeleteGuard{err: errors.New("fixture purge failure")}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision,
		func(context.Context, string, int64) (ChannelDeleteGuard, error) {
			return guard, nil
		}); !errors.Is(err, ErrChannelCleanupPending) {
		t.Fatalf("post-commit cleanup failure: %v", err)
	}
	if !guard.committed || !guard.released {
		t.Fatalf("failed guard commit/release = %v/%v", guard.committed, guard.released)
	}
	if _, err := room.repo.GetChannel(room.ctx, EventViewer{}, channel.ID); !errors.Is(err, ErrNotFound) {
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
		BridgeSource{ExternalSystem: "example", ExternalActorRef: "owner-123"}, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_bridge_sources WHERE message_id = ?", 0, accepted.Message.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM bridge_message_idempotency WHERE result_message_id = ?", 0, accepted.Message.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM bridge_event_attribution WHERE event_sequence = ?", 0, accepted.Message.AcceptedSequence)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

func TestDeleteChannelPurgesBothUnseenAndSeenReceipts(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "close-create", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "delete-close-agent")
	send := func(key string) SendMessageResult {
		request := basicMessageRequest(room, key, []string{agent.Member.ID})
		request.ChannelID = channel.ID
		return mustSend(t, room, request)
	}
	unread := send("delete-unread")
	handled := send("delete-handled")
	if _, err := room.repo.MarkInboxSeen(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID,
		[]string{handled.Message.ID}); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_receipts WHERE message_id IN (?, ?)", 0, unread.Message.ID, handled.Message.ID)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)

	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE sender_member_id=?", 0, teamupMemberID)
}

func TestDeleteChannelEventFaultRollsBackAndReleasesBarrier(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "fault-create", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	// A distinct recipient, so closing creates a notice for the sender.
	recipient := mustAttachAgent(t, room, "fault-recipient")
	request := basicMessageRequest(room, "fault-message", []string{recipient.Member.ID})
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
	if _, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, message.Message.ID); err != nil {
		t.Fatalf("event fault removed message: %v", err)
	}
	// Closing and the notice rolled back with the purge.
	if state := entryState(t, room, message.Message.ID, recipient.Member.ID); state != "unseen" {
		t.Fatalf("event fault left the entry %s", state)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE sender_member_id=?", 0, teamupMemberID)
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
	waitChannelPurge(t, room)
	// The retry closes, notifies once and purges.
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE sender_member_id=?", 0, teamupMemberID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_receipts WHERE message_id = ?", 0, message.Message.ID)
}

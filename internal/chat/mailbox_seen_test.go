package chat

import (
	"errors"
	"testing"
)

func TestSeenDismissalPreservesTime(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "seen-dismiss")
	id := simplifiedSend(t, room, agent.Member.ID, "seen-before-close", "normal", "").Message.ID
	items, err := room.repo.MarkInboxSeen(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room, room.actor, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	message, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, id)
	if err != nil || !message.ReadState[0].SeenAt.Equal(*items[0].SeenAt) {
		t.Fatalf("closed=%#v, %v", message, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE sender_member_id=?", 0, teamupMemberID)
}

func TestSeenScopeValidationRetirementAndAtomicEvent(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "seen-scope")
	id := simplifiedSend(t, room, agent.Member.ID, "seen-scope-message", "normal", "").Message.ID
	actor := ActorFromSession(agent.Issued.Session)
	for _, ids := range [][]string{nil, {id, "ntc_00000000000000000000000000"}, {"bad"}, make([]string, 101)} {
		if _, err := room.repo.MarkInboxSeen(room.ctx, actor, agent.Member.ID, ids); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("validation=%v", err)
		}
	}
	if _, err := room.repo.MarkInboxSeen(room.ctx, actor, room.boot.Human.ID, []string{id}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("scope=%v", err)
	}
	items, err := room.repo.MarkInboxSeen(room.ctx, room.actor, room.boot.Human.ID, []string{id, "msg_00000000000000000000000000"})
	if err != nil || len(items) != 2 || items[0].State != "not_found" || items[1].State != "not_found" {
		t.Fatalf("non-recipient=%#v, %v", items, err)
	}
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_seen_event BEFORE INSERT ON durable_events WHEN NEW.event_type='message.read_state.updated' BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.MarkInboxSeen(room.ctx, actor, agent.Member.ID, []string{id}); err == nil {
		t.Fatal("accepted without event")
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_receipts WHERE seen_at_us IS NOT NULL", 0)
	if _, err := room.store.DB().Exec("DROP TRIGGER fail_seen_event"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.MarkInboxSeen(room.ctx, actor, agent.Member.ID, []string{id}); err == nil {
		t.Fatal("retired session reported seen")
	}
}

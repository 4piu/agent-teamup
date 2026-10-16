package chat

import (
	"errors"
	"testing"
	"time"
)

func TestSeenKeepsUnreadEligibilityWakeStateAndFirstTime(t *testing.T) {
	room := newWakeRoom(t)
	first := room.send(t, "seen-first", "urgent")
	room.wakes(t)
	actor := ActorFromSession(room.agent.Issued.Session)
	for _, read := range []func() error{
		func() error { _, err := room.repo.ListInbox(room.ctx, room.agent.Member.ID, InboxFilter{}); return err },
		func() error { _, err := room.repo.InboxSummary(room.ctx, room.agent.Member.ID); return err },
		func() error { _, err := room.repo.GetMessage(room.ctx, first.Message.ID); return err },
	} {
		if err := read(); err != nil {
			t.Fatal(err)
		}
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE seen_at_us IS NOT NULL", 0)
	items, err := room.repo.MarkInboxSeen(room.ctx, actor, room.agent.Member.ID, []string{first.Message.ID, first.Message.ID})
	if err != nil || len(items) != 1 || items[0].State != EntryUnread || items[0].SeenAt == nil {
		t.Fatalf("seen=%#v, %v", items, err)
	}
	initial := *items[0].SeenAt
	room.clock.Advance(time.Second)
	items, err = room.repo.MarkInboxSeen(room.ctx, actor, room.agent.Member.ID, []string{first.Message.ID})
	if err != nil || !items[0].SeenAt.Equal(initial) {
		t.Fatalf("repeat=%#v, %v", items, err)
	}
	// Seeing does not touch coverage; the second urgent entry is a new batch
	// of one, announced by its own wake.
	var coveredBefore int64
	if err := room.store.DB().QueryRow("SELECT wake_covered_at_us FROM mailbox_entries WHERE message_id = ?", first.Message.ID).Scan(&coveredBefore); err != nil || coveredBefore == 0 {
		t.Fatalf("first entry coverage = %d, %v", coveredBefore, err)
	}
	room.send(t, "seen-second", "urgent")
	if wakes := room.wakes(t); len(wakes) != 1 || wakes[0].UnreadTotal != 2 || wakes[0].Kind != WakePriority {
		t.Fatalf("second urgent wakes: %#v", wakes)
	}
	var coveredAfter int64
	if err := room.store.DB().QueryRow("SELECT wake_covered_at_us FROM mailbox_entries WHERE message_id = ?", first.Message.ID).Scan(&coveredAfter); err != nil || coveredAfter != coveredBefore {
		t.Fatalf("seen changed coverage %d -> %d, %v", coveredBefore, coveredAfter, err)
	}
	summary, err := room.repo.InboxSummary(room.ctx, room.agent.Member.ID)
	if err != nil || summary.Counts.UnreadTotal != 2 || summary.Counts.UnreadPriority != 2 {
		t.Fatalf("summary=%#v, %v", summary, err)
	}
	page, err := room.repo.ListInbox(room.ctx, room.agent.Member.ID, InboxFilter{})
	if err != nil || len(page.Messages) != 2 || page.Messages[0].ReadState[0].SeenAt == nil {
		t.Fatalf("inbox=%#v, %v", page, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'message.read_state.updated' AND affected_entity_id = ?", 1, first.Message.ID)
	acks, err := room.repo.AcknowledgeInbox(room.ctx, actor, room.agent.Member.ID, []string{first.Message.ID})
	if err != nil || !acks[0].SeenAt.Equal(initial) || !acks[0].AcknowledgedAt.After(initial) {
		t.Fatalf("ack=%#v, %v", acks, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'message.read_state.updated' AND affected_entity_id = ?", 2, first.Message.ID)
}

func TestAcknowledgmentSuppliesSeenOnceAndHistoricalFinalsStayUnknown(t *testing.T) {
	room := newRoomFixture(t)
	id := mustSend(t, room, basicMessageRequest(room, "human-seen", []string{room.boot.Human.ID})).Message.ID
	items, err := room.repo.AcknowledgeInbox(room.ctx, room.actor, room.boot.Human.ID, []string{id})
	if err != nil || items[0].SeenAt == nil || !items[0].SeenAt.Equal(*items[0].AcknowledgedAt) {
		t.Fatalf("ack=%#v, %v", items, err)
	}
	room.clock.Advance(time.Second)
	if _, err := room.repo.MarkInboxSeen(room.ctx, room.actor, room.boot.Human.ID, []string{id}); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.AcknowledgeInbox(room.ctx, room.actor, room.boot.Human.ID, []string{id}); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'message.read_state.updated' AND affected_entity_id = ?", 1, id)
	// A final pre-upgrade entry had no seen column. Do not infer its date.
	historical := mustSend(t, room, basicMessageRequest(room, "historical-seen", []string{room.boot.Human.ID})).Message.ID
	if _, err := room.store.DB().Exec(`UPDATE mailbox_entries SET state='acknowledged', acknowledged_at_us=1 WHERE message_id=?`, historical); err != nil {
		t.Fatal(err)
	}
	seen, err := room.repo.MarkInboxSeen(room.ctx, room.actor, room.boot.Human.ID, []string{historical})
	if err != nil || seen[0].SeenAt != nil || seen[0].State != EntryAcknowledged {
		t.Fatalf("historical seen=%#v, %v", seen, err)
	}
	items, err = room.repo.AcknowledgeInbox(room.ctx, room.actor, room.boot.Human.ID, []string{historical})
	if err != nil || items[0].SeenAt != nil {
		t.Fatalf("historical ack=%#v, %v", items, err)
	}
}

func TestSeenClosePreservesTimeAndStillNotifiesSender(t *testing.T) {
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
	message, err := room.repo.GetMessage(room.ctx, id)
	if err != nil || message.ReadState[0].State != EntryClosed || !message.ReadState[0].SeenAt.Equal(*items[0].SeenAt) {
		t.Fatalf("closed=%#v, %v", message, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM mailbox_notices WHERE owner_member_id=?", 1, room.boot.Human.ID)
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
	if err != nil || len(items) != 2 || items[0].State != AckNotFound || items[1].State != AckNotFound {
		t.Fatalf("non-recipient=%#v, %v", items, err)
	}
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_seen_event BEFORE INSERT ON durable_events WHEN NEW.event_type='message.read_state.updated' BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.MarkInboxSeen(room.ctx, actor, agent.Member.ID, []string{id}); err == nil {
		t.Fatal("accepted without event")
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE seen_at_us IS NOT NULL", 0)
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

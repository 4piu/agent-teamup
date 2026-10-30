package chat

import (
	"database/sql"
	"errors"
	"testing"
)

// R-19/R-38: discovery and first mail commit together, in order, to one member.
func TestPrivateMailAnnouncesChannelOnceToItsMember(t *testing.T) {
	room := newRoomFixture(t)
	recipient := mustAttachAgent(t, room, "private-recipient")
	other := mustAttachAgent(t, room, "private-bystander")
	original := simplifiedSend(t, room, recipient.Member.ID, "private-original", "normal", "")
	before := int64(queryCount(t, room.store.DB(), "SELECT max(sequence) FROM durable_events"))
	send := func(rollback bool) error {
		room.repo.mu.Lock()
		defer room.repo.mu.Unlock()
		return room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
			if err := room.repo.sendTeamupMailTx(room.ctx, tx, recipient.Member.ID, original.Message.ID, "Reminder: ", "body"); err != nil {
				return err
			}
			if rollback {
				return errors.New("abort first private mail")
			}
			return nil
		})
	}
	if err := send(true); err == nil {
		t.Fatal("expected transaction rollback")
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channels WHERE private_member_id=?", 0, recipient.Member.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE sequence>?", 0, before)
	if err := send(false); err != nil {
		t.Fatal(err)
	}
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{Kind: ViewerAgent, MemberID: recipient.Member.ID}, before, 100)
	if err != nil || len(page.Events) != 2 {
		t.Fatalf("first mail events=%+v err=%v", page.Events, err)
	}
	created, accepted := page.Events[0], page.Events[1]
	if created.EventType != "channel.created" || created.ResourceType != "channel" || created.ActorRole != "system" || created.ActorMemberID != "" || created.TargetMemberID != recipient.Member.ID ||
		accepted.EventType != "message.accepted" || accepted.TargetMemberID != recipient.Member.ID || created.Sequence >= accepted.Sequence {
		t.Fatalf("first mail order/audience: %+v", page.Events)
	}
	var channel string
	if err := room.store.DB().QueryRow("SELECT channel_id FROM messages WHERE message_id=?", accepted.ResourceID).Scan(&channel); err != nil || channel != created.ResourceID {
		t.Fatalf("mail channel=%q created=%q err=%v", channel, created.ResourceID, err)
	}
	if err := send(false); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='channel.created' AND affected_entity_id=? AND target_member_id=?", 1, channel, recipient.Member.ID)
	second, err := room.repo.ListPublicEvents(room.ctx, EventViewer{Kind: ViewerAgent, MemberID: recipient.Member.ID}, accepted.Sequence, 100)
	if err != nil || len(second.Events) != 1 || second.Events[0].EventType != "message.accepted" || second.Events[0].TargetMemberID != recipient.Member.ID {
		t.Fatalf("second mail events=%+v err=%v", second.Events, err)
	}
	for _, viewer := range []EventViewer{{Kind: ViewerAgent, MemberID: other.Member.ID}, {MemberID: room.boot.Human.ID}, {Kind: ViewerService}} {
		page, err := room.repo.ListPublicEvents(room.ctx, viewer, before, 100)
		if err != nil || len(page.Events) != 0 {
			t.Fatalf("private mail leaked to %+v: events=%+v err=%v", viewer, page.Events, err)
		}
	}
}

package chat

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestHistoryInvolvingMemberUsesOneUnionAndExactPaging(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "involving-a")
	b := mustAttachAgent(t, room, "involving-b")
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "involving-channel", "other", "")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	send := func(actor Actor, channelID string, recipients []string, reply string) Message {
		t.Helper()
		count++
		result, err := room.repo.SendMessage(room.ctx, actor, SendMessageRequest{IdempotencyKey: fmt.Sprintf("involving-%d", count),
			ChannelID: channelID, RecipientIDs: recipients, ContentFormat: "text/plain", ContentText: "involving history", Priority: "normal", ReplyToMessageID: reply})
		if err != nil {
			t.Fatal(err)
		}
		return result.Message
	}
	human := room.boot.Human.ID
	original := send(room.actor, room.boot.Global.ID, []string{a.Member.ID}, "")
	addressed := send(ActorFromSession(a.Issued.Session), channel.ID, []string{human, b.Member.ID}, "")
	reply := send(ActorFromSession(a.Issued.Session), channel.ID, []string{b.Member.ID}, original.ID)
	// A reply to somebody else's reply is not recursively part of this view.
	send(ActorFromSession(b.Issued.Session), channel.ID, []string{a.Member.ID}, reply.ID)
	send(ActorFromSession(a.Issued.Session), room.boot.Global.ID, []string{b.Member.ID}, "")
	overlap := send(room.actor, channel.ID, []string{human, a.Member.ID, b.Member.ID}, original.ID)
	want := []string{original.ID, addressed.ID, reply.ID, overlap.ID}
	ids := func(page MessagePage) []string {
		values := make([]string, len(page.Messages))
		for i, value := range page.Messages {
			values[i] = value.ID
		}
		return values
	}
	filter := MessageFilter{InvolvingMemberID: human, Limit: 100}
	page, err := room.repo.ListMessages(room.ctx, filter)
	if err != nil || !reflect.DeepEqual(ids(page), want) {
		t.Fatalf("union = %v, %v; want %v", ids(page), err, want)
	}
	filter.Limit = 2
	first, err := room.repo.ListMessages(room.ctx, filter)
	if err != nil || !first.HasMore {
		t.Fatalf("first = %+v, %v", first, err)
	}
	filter.AfterSequence = first.NextAfterSequence
	second, err := room.repo.ListMessages(room.ctx, filter)
	if err != nil || second.HasMore || !reflect.DeepEqual(append(ids(first), ids(second)...), want) {
		t.Fatalf("forward = %+v, %+v, %v", first, second, err)
	}
	latest := int64(1 << 40)
	filter.AfterSequence = 0
	filter.AtOrBeforeSequence = &latest
	first, err = room.repo.ListMessages(room.ctx, filter)
	if err != nil || !first.HasMore || !reflect.DeepEqual(ids(first), want[2:]) {
		t.Fatalf("backward first = %+v, %v", first, err)
	}
	filter.AtOrBeforeSequence = first.NextAtOrBeforeSequence
	second, err = room.repo.ListMessages(room.ctx, filter)
	if err != nil || second.HasMore || !reflect.DeepEqual(ids(second), want[:2]) {
		t.Fatalf("backward second = %+v, %v", second, err)
	}
	filter = MessageFilter{InvolvingMemberID: human, ChannelID: channel.ID, SenderMemberID: a.Member.ID, Text: "history"}
	page, err = room.repo.ListMessages(room.ctx, filter)
	if err != nil || !reflect.DeepEqual(ids(page), []string{addressed.ID, reply.ID}) {
		t.Fatalf("AND filters = %+v, %v", page, err)
	}
	if _, err := room.repo.ListMessages(room.ctx, MessageFilter{InvolvingMemberID: "not-a-member-id"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid member = %v", err)
	}
	// Record the actual planner, rather than promising a multi-index OR. The
	// sequence index walks candidates; each EXISTS uses its own keyed lookup.
	rows, err := room.store.DB().QueryContext(room.ctx, `EXPLAIN QUERY PLAN `+messageSelect+` WHERE m.accepted_sequence <= ? AND
(m.sender_member_id = ? OR EXISTS (SELECT 1 FROM message_recipients mr WHERE mr.message_id = m.message_id AND mr.recipient_member_id = ?)
OR EXISTS (SELECT 1 FROM messages original WHERE original.message_id = m.reply_to_message_id AND original.sender_member_id = ?))
ORDER BY m.accepted_sequence DESC, m.message_id DESC LIMIT 21`, latest, human, human, human)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log(strings.Join(plan, "\n"))
}

package chat

import (
	"errors"
	"testing"
	"time"
)

func TestReplyFromCitedAnswerAndWrongAudience(t *testing.T) {
	for _, toSender := range []bool{true, false} {
		t.Run(map[bool]string{true: "to-sender", false: "to-other"}[toSender], func(t *testing.T) {
			room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
			b := mustAttachAgent(t, room, "b")
			c := mustAttachAgent(t, room, "c")
			within := int64(1000)
			req := basicMessageRequest(room, "request", []string{b.Member.ID})
			req.ReplyWithinMS = &within
			original := mustSend(t, room, req)
			target := c.Member.ID
			if toSender {
				target = room.boot.Human.ID
			}
			answer := basicMessageRequest(room, "answer", []string{target})
			answer.ContentText = "Completed " + original.Message.ID + " (" + original.Message.ID + ")"
			if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(b.Issued.Session), answer); err != nil {
				t.Fatal(err)
			}
			want := 0
			if toSender {
				want = 1
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND reply_state='replied'`, want, original.Message.ID)
			room.clock.Advance(time.Second)
			if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
				t.Fatal(err)
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1-want, original.Message.ID)
		})
	}
}

func TestReplyFromDeadlineNeedsAnOwingRecipient(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	b := mustAttachAgent(t, room, "b")
	c := mustAttachAgent(t, room, "c")
	for _, tc := range []struct {
		name, reason string
		recipients   []string
	}{
		{"several", "reply_from_required", []string{b.Member.ID, c.Member.ID}},
		{"self", "reply_from_no_recipient", []string{room.boot.Human.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := basicMessageRequest(room, tc.name, tc.recipients)
			within := int64(1000)
			req.ReplyWithinMS = &within
			_, err := room.repo.SendMessage(room.ctx, room.actor, req)
			var deadline *ReplyDeadlineError
			if !errors.As(err, &deadline) || deadline.Reason != tc.reason {
				t.Fatalf("got %v; want %s", err, tc.reason)
			}
		})
	}
}

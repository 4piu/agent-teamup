package chat

import (
	"errors"
	"fmt"
	"strings"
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

func TestReplyFromNamedReceiptsAndCopiedReplies(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	b := mustAttachAgent(t, room, "b")
	c := mustAttachAgent(t, room, "c")
	within := int64(1000)
	req := basicMessageRequest(room, "named", []string{b.Member.ID, c.Member.ID})
	req.ReplyWithinMS = &within
	req.ReplyFromMemberIDs = []string{b.Member.ID}
	sent := mustSend(t, room, req)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND owes_reply=1 AND open_reply_by_us IS NOT NULL`, 1, sent.Message.ID)
	for _, state := range sent.Message.Document().ReadState {
		if state.OwesReply != (state.MemberID == b.Member.ID) {
			t.Fatalf("state=%+v", state)
		}
	}
	answer := basicMessageRequest(room, "copied-answer", []string{room.boot.Human.ID})
	answer.ContentText = "done " + sent.Message.ID
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(c.Issued.Session), answer); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND reply_state='replied'`, 0, sent.Message.ID)
	// Threaded replies from copied recipients retain their existing semantics.
	answer.IdempotencyKey = "copied-thread"
	answer.ReplyToMessageID = sent.Message.ID
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(c.Issued.Session), answer); err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, "replied", sent.Message.ID, c.Member.ID)
	room.clock.Advance(time.Second)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
	assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, "reminded", sent.Message.ID, b.Member.ID)
}

func TestReplyFromRefusalsAndQuestionDefault(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	b := mustAttachAgent(t, room, "b")
	c := mustAttachAgent(t, room, "c")
	outsider := mustAttachAgent(t, room, "outsider")
	within := int64(1000)
	for _, tc := range []struct {
		name, reason, text string
		from               []string
		deadline, batch    bool
	}{
		{"without", "reply_from_without_deadline", "reply_from_member_ids needs reply_by or reply_within_ms.", []string{b.Member.ID}, false, false},
		{"sender", "reply_from_not_recipient", "Everyone in reply_from_member_ids must be a recipient other than you.", []string{room.boot.Human.ID}, true, false},
		{"outside", "reply_from_not_recipient", "Everyone in reply_from_member_ids must be a recipient other than you.", []string{outsider.Member.ID}, true, false},
		{"required", "reply_from_required", "Name who owes the reply in reply_from_member_ids; this message has several recipients.", nil, true, false},
		{"answerer", "reply_from_not_answerer", "A question set's reply is owed by its answerer only.", []string{c.Member.ID}, true, true},
		{"answerer-plus", "reply_from_not_answerer", "A question set's reply is owed by its answerer only.", []string{b.Member.ID, c.Member.ID}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := basicMessageRequest(room, tc.name, []string{b.Member.ID, c.Member.ID})
			req.ReplyFromMemberIDs = tc.from
			if tc.deadline {
				req.ReplyWithinMS = &within
			}
			if tc.batch {
				req.QuestionBatch = sampleBatch(b.Member.ID)
			}
			_, err := room.repo.SendMessage(room.ctx, room.actor, req)
			var deadline *ReplyDeadlineError
			if !errors.As(err, &deadline) || deadline.Reason != tc.reason || err.Error() != tc.text {
				t.Fatalf("err=%v; want %s: %s", err, tc.reason, tc.text)
			}
		})
	}
	req := basicMessageRequest(room, "question-default", []string{b.Member.ID, c.Member.ID})
	req.ReplyWithinMS = &within
	req.QuestionBatch = sampleBatch(b.Member.ID)
	sent := mustSend(t, room, req)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND owes_reply=1 AND member_id=?`, 1, sent.Message.ID, b.Member.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND owes_reply=1`, 1, sent.Message.ID)
	req.IdempotencyKey = "no-deadline"
	req.QuestionBatch = nil
	req.ReplyWithinMS = nil
	sent = mustSend(t, room, req)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND owes_reply=1`, 0, sent.Message.ID)
}

func TestReplyFromCitationLimitAndReplay(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	b := mustAttachAgent(t, room, "b")
	within := int64(1000)
	var ids []string
	for i := 0; i < 21; i++ {
		req := basicMessageRequest(room, fmt.Sprintf("request-%d", i), []string{b.Member.ID})
		req.ReplyWithinMS = &within
		sent := mustSend(t, room, req)
		ids = append(ids, sent.Message.ID)
	}
	answer := basicMessageRequest(room, "answer-limit", []string{room.boot.Human.ID})
	answer.ContentText = strings.Repeat(ids[0]+" ", 25) + strings.Join(ids[1:], " ")
	result, err := room.repo.SendMessage(room.ctx, ActorFromSession(b.Issued.Session), answer)
	if err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE reply_state='replied'`, 20)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND reply_state='replied'`, 0, ids[20])
	replay, err := room.repo.SendMessage(room.ctx, ActorFromSession(b.Issued.Session), answer)
	if err != nil || !replay.Replayed || result.Message.ID != replay.Message.ID {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='message.read_state.updated'`, 20)
}

func TestReplyFromInputShapeAndCanonicalDigest(t *testing.T) {
	room := newRoomFixture(t)
	b := mustAttachAgent(t, room, "b")
	c := mustAttachAgent(t, room, "c")
	req := basicMessageRequest(room, "canonical", []string{b.Member.ID, c.Member.ID})
	for _, from := range [][]string{{}, {b.Member.ID, b.Member.ID}, {"invalid"}, make([]string, 101)} {
		req.ReplyFromMemberIDs = from
		if _, err := prepareMessageRequest(req); err == nil {
			t.Fatalf("accepted %v", from)
		}
	}
	within := int64(1000)
	req.ReplyWithinMS = &within
	req.ReplyFromMemberIDs = []string{c.Member.ID, b.Member.ID}
	original := mustSend(t, room, req)
	req.ReplyFromMemberIDs = []string{b.Member.ID, c.Member.ID}
	replay := mustSend(t, room, req)
	if !replay.Replayed || original.Message.ID != replay.Message.ID {
		t.Fatal("order changed digest")
	}
	req.ReplyFromMemberIDs = []string{b.Member.ID}
	if _, err := room.repo.SendMessage(room.ctx, room.actor, req); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed obligation: %v", err)
	}
}

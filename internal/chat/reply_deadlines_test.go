package chat

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestReplyDeadlineOfflineCreatesExactlyOneReminderAndOverdueNotice(t *testing.T) {
	room := newRoomFixture(t)
	recipient, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "reply-offline"}, "Offline worker", "")
	if err != nil {
		t.Fatal(err)
	}
	within := int64(1000)
	request := basicMessageRequest(room, "reply-deadline-offline", []string{recipient.ID})
	request.ReplyWithinMS = &within
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Message.ReplyBy == nil || !result.Message.ReplyBy.Equal(testEpoch.Add(time.Second)) {
		t.Fatalf("reply_by=%v", result.Message.ReplyBy)
	}
	room.clock.Advance(time.Second)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key=?`, 1, "reply_requested:"+result.Message.ID+":"+recipient.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key=?`, 1, "reply_overdue:"+result.Message.ID+":"+recipient.ID)
	assertString(t, room.store.DB(), `SELECT reply_state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?`, "notified", result.Message.ID, recipient.ID)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 2, result.Message.ID)
}

func TestReplyDeadlineValidation(t *testing.T) {
	room := newRoomFixture(t)
	zero := int64(0)
	future := testEpoch.Add(time.Minute).Format(time.RFC3339)
	for _, tc := range []struct {
		name, by string
		within   *int64
		reason   string
	}{
		{"both", future, &zero, "both_given"}, {"past", testEpoch.Add(-time.Second).Format(time.RFC3339), nil, "in_past"}, {"bad", "tomorrow", nil, "invalid_time"}, {"zero", "", &zero, "invalid_duration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := basicMessageRequest(room, "invalid-"+tc.name, []string{room.boot.Human.ID})
			req.ReplyBy = tc.by
			req.ReplyWithinMS = tc.within
			_, err := room.repo.SendMessage(room.ctx, room.actor, req)
			var target *ReplyDeadlineError
			if !errors.As(err, &target) || target.Reason != tc.reason {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestReplyDeadlineVolume200ByThree(t *testing.T) {
	config := Config{RateLimits: RateLimits{CreateActorBurst: 1000, CreateActorPerMinute: 1000, CreateProjectBurst: 1000, CreateProjectPerMinute: 1000, CommandAgentBurst: 64, CommandAgentPerMinute: 600, CommandProjectBurst: 256, CommandProjectPerMinute: 4096}}
	room := newRoomFixtureWithConfig(t, config)
	var recipients []string
	for i := 0; i < 3; i++ {
		member, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: fmt.Sprintf("volume-%d", i)}, fmt.Sprintf("Worker %d", i), "")
		if err != nil {
			t.Fatal(err)
		}
		recipients = append(recipients, member.ID)
	}
	within := int64(1)
	for i := 0; i < 200; i++ {
		req := basicMessageRequest(room, fmt.Sprintf("volume-%03d", i), recipients)
		req.ReplyWithinMS = &within
		if _, err := room.repo.SendMessage(room.ctx, room.actor, req); err != nil {
			t.Fatal(err)
		}
	}
	room.clock.Advance(time.Millisecond)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE kind='reply_requested'`, 600)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE kind='reply_overdue'`, 600)
}

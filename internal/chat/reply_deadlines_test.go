package chat

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

func TestReplyDeadlineOfflineCreatesExactlyOneReminderAndOverdueNotice(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	sender := mustAttachAgent(t, room, "reply-offline-sender")
	recipient, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "reply-offline"}, "Offline worker", "")
	if err != nil {
		t.Fatal(err)
	}
	within := int64(1000)
	request := basicMessageRequest(room, "reply-deadline-offline", []string{recipient.ID})
	request.ReplyWithinMS = &within
	result, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), request)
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
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	zero := int64(0)
	tooLarge := int64(1 << 53)
	future := testEpoch.Add(time.Minute).Format(time.RFC3339)
	for _, tc := range []struct {
		name, by string
		within   *int64
		reason   string
	}{
		{"both", future, &zero, "both_given"}, {"past", testEpoch.Add(-time.Second).Format(time.RFC3339), nil, "in_past"}, {"bad", "tomorrow", nil, "invalid_time"}, {"empty", "", nil, "invalid_time"}, {"zero", "", &zero, "invalid_duration"}, {"large", "", &tooLarge, "out_of_range"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := basicMessageRequest(room, "invalid-"+tc.name, []string{room.boot.Human.ID})
			if tc.name != "zero" && tc.name != "large" {
				req.ReplyBy = &tc.by
			}
			req.ReplyWithinMS = tc.within
			_, err := room.repo.SendMessage(room.ctx, room.actor, req)
			var target *ReplyDeadlineError
			if !errors.As(err, &target) || target.Reason != tc.reason {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestReplyDeadlineAppliesOnlyToAgentRecipients(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	sender := mustAttachAgent(t, room, "reply-agent-sender")
	recipient := mustAttachAgent(t, room, "reply-agent-recipient")
	within := int64(1)
	req := basicMessageRequest(room, "reply-agent-only", []string{recipient.Member.ID, room.boot.Human.ID})
	req.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Millisecond)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Minute)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 2, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE owner_member_id=? AND identity_key LIKE 'reply_%:'||?||':%'`, 0, room.boot.Human.ID, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_entries WHERE message_id=? AND recipient_member_id=? AND reply_state IS NULL AND replied_at_us IS NULL`, 1, sent.Message.ID, room.boot.Human.ID)
}

func TestHumanSenderOwnsNoReplyOverdueNotice(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	recipient := mustAttachAgent(t, room, "reply-human-sender-recipient")
	within := int64(1)
	req := basicMessageRequest(room, "reply-human-sender", []string{recipient.Member.ID})
	req.ReplyWithinMS = &within
	sent := mustSend(t, room, req)
	room.clock.Advance(time.Millisecond)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Minute)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key=?`, 1, "reply_requested:"+sent.Message.ID+":"+recipient.Member.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE kind='reply_overdue' AND identity_key LIKE '%'||?||'%'`, 0, sent.Message.ID)
}

func TestReplyDeadlineVolume200ByThree(t *testing.T) {
	config := Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}, RateLimits: RateLimits{CreateActorBurst: 1000, CreateActorPerMinute: 1000, CreateProjectBurst: 1000, CreateProjectPerMinute: 1000, CommandAgentBurst: 64, CommandAgentPerMinute: 600, CommandProjectBurst: 256, CommandProjectPerMinute: 4096}}
	room := newRoomFixtureWithConfig(t, config)
	sender := mustAttachAgent(t, room, "reply-volume-sender")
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
		if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req); err != nil {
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

func TestReplyBeforeDeadlineRetiresHandlingAndSelfAddressStaysNull(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	agent := mustAttachAgent(t, room, "reply-before")
	within := int64(1000)
	req := basicMessageRequest(room, "reply-before-request", []string{agent.Member.ID, room.boot.Human.ID})
	req.ReplyWithinMS = &within
	sent := mustSend(t, room, req)
	reply := basicMessageRequest(room, "reply-before-return", []string{room.boot.Human.ID})
	reply.ReplyToMessageID = sent.Message.ID
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), reply); err != nil {
		t.Fatal(err)
	}
	selfReply := basicMessageRequest(room, "self-addressed-reply", []string{agent.Member.ID})
	selfReply.ReplyToMessageID = sent.Message.ID
	if _, err := room.repo.SendMessage(room.ctx, room.actor, selfReply); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Second)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), `SELECT reply_state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?`, "replied", sent.Message.ID, agent.Member.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_entries WHERE message_id=? AND recipient_member_id=? AND reply_state IS NULL AND replied_at_us IS NULL`, 1, sent.Message.ID, room.boot.Human.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 0, sent.Message.ID)
}

func TestReplyDuringGraceAcknowledgesReminderAndSuppressesOverdue(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	agent := mustAttachAgent(t, room, "reply-grace")
	mustPublishReadyAgent(t, room, agent)
	within := int64(1000)
	req := basicMessageRequest(room, "reply-grace-request", []string{agent.Member.ID})
	req.ReplyWithinMS = &within
	sent := mustSend(t, room, req)
	room.clock.Advance(time.Second)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), `SELECT reply_state FROM mailbox_entries WHERE message_id=?`, "reminded", sent.Message.ID)
	reply := basicMessageRequest(room, "reply-in-grace", []string{room.boot.Human.ID})
	reply.ReplyToMessageID = sent.Message.ID
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), reply); err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), `SELECT state FROM mailbox_notices WHERE identity_key=?`, "acknowledged", "reply_requested:"+sent.Message.ID+":"+agent.Member.ID)
	room.clock.Advance(time.Minute)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE kind='reply_overdue' AND identity_key LIKE '%'||?||'%'`, 0, sent.Message.ID)
}

func TestRemindableRecipientPassesGraceWithOneRemindedOverdue(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	sender := mustAttachAgent(t, room, "reply-grace-overdue-sender")
	agent := mustAttachAgent(t, room, "reply-grace-overdue")
	mustPublishReadyAgent(t, room, agent)
	within := int64(1)
	req := basicMessageRequest(room, "reply-grace-overdue-request", []string{agent.Member.ID})
	req.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Millisecond)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Minute)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := room.store.DB().QueryRow(`SELECT body_json FROM mailbox_notices WHERE identity_key=?`, "reply_overdue:"+sent.Message.ID+":"+agent.Member.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var body ReplyOverdueNotice
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Reminded {
		t.Fatalf("overdue body=%+v", body)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE kind='reply_overdue' AND identity_key LIKE '%'||?||'%'`, 1, sent.Message.ID)
}

func TestRemovedSenderProducesNoOverdue(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	sender := mustAttachAgent(t, room, "reply-removed-sender")
	recipient := mustAttachAgent(t, room, "reply-removed-recipient")
	mustPublishReadyAgent(t, room, recipient)
	within := int64(1)
	req := basicMessageRequest(room, "reply-removed-sender-request", []string{recipient.Member.ID})
	req.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Millisecond)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room, room.actor, sender.Member.ID); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Minute)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE kind='reply_overdue' AND identity_key LIKE '%'||?||'%'`, 0, sent.Message.ID)
}

func TestReplyGraceZeroAndReplayAfterDeadline(t *testing.T) {
	selected := settings.Defaults()
	selected.ReplyGraceMS = 0
	room := newRoomFixtureWithConfig(t, Config{Settings: &selected, Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	sender := mustAttachAgent(t, room, "reply-zero-sender")
	agent := mustAttachAgent(t, room, "reply-zero")
	mustPublishReadyAgent(t, room, agent)
	within := int64(1)
	req := basicMessageRequest(room, "reply-zero-request", []string{agent.Member.ID})
	req.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Millisecond)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 2, sent.Message.ID)
	replayed, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil || !replayed.Replayed || replayed.Message.ID != sent.Message.ID {
		t.Fatalf("replay=%#v err=%v", replayed, err)
	}
}

func TestDismissedRecipientCannotRearmDeadlineTimer(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	agent := mustAttachAgent(t, room, "reply-dismissed")
	within := int64(1)
	req := basicMessageRequest(room, "reply-dismissed-request", []string{agent.Member.ID})
	req.ReplyWithinMS = &within
	sent := mustSend(t, room, req)
	before := scheduler.Count()
	if _, err := dismissMember(room, room.actor, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Millisecond)
	scheduler.Fire(before - 1)
	if scheduler.Count() != before {
		t.Fatalf("removed recipient re-armed timer: before=%d after=%d", before, scheduler.Count())
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 0, sent.Message.ID)
}

func TestReplyDeadlineTimerFailureIsReportedAndRearmed(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	agent := mustAttachAgent(t, room, "reply-timer-fail")
	within := int64(1)
	req := basicMessageRequest(room, "reply-timer-fail-request", []string{agent.Member.ID})
	req.ReplyWithinMS = &within
	mustSend(t, room, req)
	deadlineTimer := scheduler.Count() - 1
	room.clock.Advance(time.Millisecond)
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_reply_deadline BEFORE UPDATE OF reply_state ON mailbox_entries BEGIN SELECT RAISE(ABORT,'deadline failure'); END`); err != nil {
		t.Fatal(err)
	}
	var reported error
	room.repo.reportReplyDeadlineError = func(err error) { reported = err }
	beforeFire := scheduler.Count()
	scheduler.Fire(deadlineTimer)
	if reported == nil || scheduler.Count() != beforeFire+1 {
		t.Fatalf("reported=%v timers before=%d after=%d", reported, beforeFire, scheduler.Count())
	}
}

func TestReplyDeadlineTimerQueryFailureIsReportedAndRearmed(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	var reported error
	room.repo.reportReplyDeadlineError = func(err error) { reported = err }
	if err := room.store.Close(); err != nil {
		t.Fatal(err)
	}
	room.repo.mu.Lock()
	room.repo.scheduleReplyDeadline()
	room.repo.mu.Unlock()
	if reported == nil || scheduler.Count() != 1 {
		t.Fatalf("reported=%v timers=%d", reported, scheduler.Count())
	}
}

func TestReplyDeadlineTimerRunsDuePass(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	sender := mustAttachAgent(t, room, "reply-timer-sender")
	recipient, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "reply-timer"}, "Timer worker", "")
	if err != nil {
		t.Fatal(err)
	}
	within := int64(1)
	req := basicMessageRequest(room, "reply-timer-request", []string{recipient.ID})
	req.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil {
		t.Fatal(err)
	}
	deadlineTimer := scheduler.Count() - 1
	room.clock.Advance(time.Millisecond)
	scheduler.Fire(deadlineTimer)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 2, sent.Message.ID)
}

func TestReplyDeadlineStartupReconcilesDurableDueWork(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	sender := mustAttachAgent(t, room, "reply-restart-sender")
	recipient, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "reply-restart"}, "Restart worker", "")
	if err != nil {
		t.Fatal(err)
	}
	within := int64(1)
	req := basicMessageRequest(room, "reply-restart-request", []string{recipient.ID})
	req.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil {
		t.Fatal(err)
	}
	futureWithin := int64(60000)
	futureReq := basicMessageRequest(room, "reply-restart-future", []string{recipient.ID})
	futureReq.ReplyWithinMS = &futureWithin
	future, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), futureReq)
	if err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Millisecond)
	restartScheduler := &fakeLiveScheduler{}
	restarted, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock, Live: LiveConfig{AfterFunc: restartScheduler.AfterFunc}})
	if err != nil {
		t.Fatal(err)
	}
	if restarted == nil {
		t.Fatal("restart returned nil repository")
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 2, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 0, future.Message.ID)
	if restartScheduler.Count() != 1 {
		t.Fatalf("startup did not schedule future deadline: timers=%d", restartScheduler.Count())
	}
}

func TestReplyAndDuePassRaceCreatesAtMostOneOfEachNotice(t *testing.T) {
	for i := 0; i < 8; i++ {
		room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
		agent := mustAttachAgent(t, room, fmt.Sprintf("reply-race-%d", i))
		within := int64(1)
		req := basicMessageRequest(room, fmt.Sprintf("reply-race-request-%d", i), []string{agent.Member.ID})
		req.ReplyWithinMS = &within
		sent := mustSend(t, room, req)
		room.clock.Advance(time.Millisecond)
		reply := basicMessageRequest(room, fmt.Sprintf("reply-race-return-%d", i), []string{room.boot.Human.ID})
		reply.ReplyToMessageID = sent.Message.ID
		errs := make(chan error, 2)
		go func() {
			_, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), reply)
			errs <- err
		}()
		go func() { errs <- room.repo.ReconcileReplyDeadlines(room.ctx) }()
		for j := 0; j < 2; j++ {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		var reminders, count int
		if err := room.store.DB().QueryRow(`SELECT count(*) FROM mailbox_notices WHERE kind='reply_requested' AND identity_key LIKE '%'||?||'%'`, sent.Message.ID).Scan(&reminders); err != nil || reminders > 1 {
			t.Fatalf("reminders=%d err=%v", reminders, err)
		}
		if err := room.store.DB().QueryRow(`SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, sent.Message.ID).Scan(&count); err != nil || count > 2 {
			t.Fatalf("notices=%d err=%v", count, err)
		}
		assertString(t, room.store.DB(), `SELECT reply_state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?`, "replied", sent.Message.ID, agent.Member.ID)
	}
}

func TestReplyDeadlineDueIndexContainsOnlyDeadlineMessages(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	recipient, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "reply-index"}, "Index worker", "")
	if err != nil {
		t.Fatal(err)
	}
	mustSend(t, room, basicMessageRequest(room, "ordinary-index", []string{recipient.ID}))
	within := int64(1000)
	deadline := basicMessageRequest(room, "deadline-index", []string{recipient.ID})
	deadline.ReplyWithinMS = &within
	mustSend(t, room, deadline)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM messages INDEXED BY messages_by_reply_due WHERE reply_by_us IS NOT NULL`, 1)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM sqlite_schema WHERE type='index' AND name='mailbox_entries_reply_due'`, 0)
	if !strings.Contains(replyDeadlineDueQuery, "INDEXED BY messages_by_reply_due") {
		t.Fatal("production due query lost forced deadline index")
	}
	if !strings.Contains(replyDeadlineMinQuery, "INDEXED BY messages_by_reply_due") {
		t.Fatal("production min query lost forced deadline index")
	}
	assertReplyDeadlineQueryUsesIndex(t, room, "EXPLAIN QUERY PLAN "+replyDeadlineDueQuery, room.clock.Now().Add(time.Second).UnixMicro(), int64(60000000), room.clock.Now().Add(time.Minute).UnixMicro())
	assertReplyDeadlineQueryUsesIndex(t, room, "EXPLAIN QUERY PLAN "+replyDeadlineMinQuery, int64(60000000))
}

func assertReplyDeadlineQueryUsesIndex(t *testing.T, room *roomFixture, query string, args ...any) {
	t.Helper()
	rows, err := room.store.DB().Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	used := false
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "messages_by_reply_due") {
			used = true
		}
	}
	if !used {
		t.Fatal("production reply-deadline query plan did not use messages_by_reply_due")
	}
}

func TestAdminAuthorizationCannotReconcileDeadlines(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	recipient, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "reply-admin"}, "Admin worker", "")
	if err != nil {
		t.Fatal(err)
	}
	within := int64(1)
	req := basicMessageRequest(room, "reply-admin-request", []string{recipient.ID})
	req.ReplyWithinMS = &within
	sent := mustSend(t, room, req)
	room.clock.Advance(time.Millisecond)
	if _, err := room.repo.RoomSettings(room.ctx, room.actor); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_notices WHERE identity_key LIKE 'reply_%:'||?||':%'`, 0, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM mailbox_entries WHERE message_id=? AND reply_state IS NULL`, 1, sent.Message.ID)
}

func TestHistoricalActivityIsReportedUnknown(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	sender := mustAttachAgent(t, room, "reply-historical-sender")
	agent := mustAttachAgent(t, room, "reply-historical")
	within := int64(1000)
	req := basicMessageRequest(room, "reply-historical-request", []string{agent.Member.ID})
	req.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil {
		t.Fatal(err)
	}
	member := agent.Member
	member.Presence = "online"
	member.Activity = &MemberActivity{Status: "busy", Reason: reason("working", "old turn"), Historical: true}
	item := deadlineItem{messageID: sent.Message.ID, recipientID: agent.Member.ID, senderID: sender.Member.ID, channelID: room.boot.Global.ID, channelName: room.boot.Global.Name, text: req.ContentText, replyBy: sent.Message.ReplyBy.UnixMicro(), seen: sql.NullInt64{Valid: true, Int64: room.clock.Now().UnixMicro()}}
	room.repo.mu.Lock()
	writeErr := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
		return room.repo.createReplyOverdueTx(room.ctx, tx, item, member, true, sent.Message.ReplyBy.Format(time.RFC3339Nano), req.ContentText, room.clock.Now().UnixMicro())
	})
	room.repo.mu.Unlock()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	var raw string
	if err := room.store.DB().QueryRow(`SELECT body_json FROM mailbox_notices WHERE identity_key=?`, "reply_overdue:"+sent.Message.ID+":"+agent.Member.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var body ReplyOverdueNotice
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	if body.ActivityStatus != "unknown" || body.ActivityReason != nil || body.ActivityObservedAt != nil {
		t.Fatalf("historical body=%+v", body)
	}
}

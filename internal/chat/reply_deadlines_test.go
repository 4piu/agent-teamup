package chat

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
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
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, result.Message.ID)
	assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, "notified", result.Message.ID, recipient.ID)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, result.Message.ID)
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
	req.ReplyFromMemberIDs = req.RecipientIDs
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
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages m JOIN message_receipts e ON e.message_id=m.message_id WHERE e.member_id=? AND m.regarding_message_id=?`, 0, room.boot.Human.ID, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND member_id=? AND reply_state IS NULL AND replied_at_us IS NULL`, 1, sent.Message.ID, room.boot.Human.ID)
}

func TestHumanSenderGetsOrdinaryDeadlineMail(t *testing.T) {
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
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
}

func TestReplyDeadlineVolume200ByThree(t *testing.T) {
	config := Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}}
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
		req.ReplyFromMemberIDs = recipients
		req.ReplyWithinMS = &within
		if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req); err != nil {
			t.Fatal(err)
		}
	}
	room.clock.Advance(time.Millisecond)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE reply_state='notified'`, 600)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE sender_member_id=?`, 600, teamupMemberID)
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
	assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, "replied", sent.Message.ID, agent.Member.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND member_id=? AND reply_state IS NULL AND replied_at_us IS NULL`, 1, sent.Message.ID, room.boot.Human.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 0, sent.Message.ID)
}

func TestReplyAfterReminderRecordsReplyAndDoesNotSendAnotherMail(t *testing.T) {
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
	assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=?`, "reminded", sent.Message.ID)
	reply := basicMessageRequest(room, "reply-in-grace", []string{room.boot.Human.ID})
	reply.ReplyToMessageID = sent.Message.ID
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), reply); err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, "replied", sent.Message.ID, agent.Member.ID)
	room.clock.Advance(time.Minute)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
}

func TestReplayAfterDeadline(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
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
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
	replayed, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
	if err != nil || !replayed.Replayed || replayed.Message.ID != sent.Message.ID {
		t.Fatalf("replay=%#v err=%v", replayed, err)
	}
}

func TestDismissedRecipientNotifiesSenderOnce(t *testing.T) {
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
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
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
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_reply_deadline BEFORE UPDATE OF reply_state ON message_receipts BEGIN SELECT RAISE(ABORT,'deadline failure'); END`); err != nil {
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
	// The deadline timer and the idle timer each re-arm after a failed query.
	if reported == nil || scheduler.Count() != 2 {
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
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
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
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 1, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 0, future.Message.ID)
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
		if err := room.store.DB().QueryRow(`SELECT count(*) FROM messages WHERE regarding_message_id=?`, sent.Message.ID).Scan(&reminders); err != nil || reminders > 1 {
			t.Fatalf("reminders=%d err=%v", reminders, err)
		}
		if err := room.store.DB().QueryRow(`SELECT count(*) FROM messages WHERE regarding_message_id=?`, sent.Message.ID).Scan(&count); err != nil || count > 1 {
			t.Fatalf("notices=%d err=%v", count, err)
		}
		assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, "replied", sent.Message.ID, agent.Member.ID)
	}
}

func TestReplyDeadlineSetHoldsOnlyOpenAgentDeadlines(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	recipient, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "reply-index"}, "Index worker", "")
	if err != nil {
		t.Fatal(err)
	}
	mustSend(t, room, basicMessageRequest(room, "ordinary-index", []string{recipient.ID}))
	within := int64(1000)
	deadline := basicMessageRequest(room, "deadline-index", []string{recipient.ID})
	deadline.ReplyWithinMS = &within
	sent := mustSend(t, room, deadline)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE open_reply_by_us IS NOT NULL`, 1)
	assertReplyDeadlineQueryUsesIndex(t, room, "EXPLAIN QUERY PLAN "+replyDeadlineDueQuery, room.clock.Now().Add(time.Second).UnixMicro())
	assertReplyDeadlineQueryUsesIndex(t, room, "EXPLAIN QUERY PLAN "+replyDeadlineMinQuery)
	if _, err := room.store.DB().Exec(`UPDATE message_receipts SET open_reply_by_us=NULL WHERE message_id=?`, sent.Message.ID); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE open_reply_by_us IS NOT NULL`, 0)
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
		if strings.Contains(detail, "message_receipts_open_deadline") {
			used = true
		}
	}
	if !used {
		t.Fatal("production reply-deadline query plan did not use message_receipts_open_deadline")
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
	if _, err := room.repo.RoomInstructions(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 0, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND reply_state IS NULL`, 1, sent.Message.ID)
}

// R-3: assert the timer after public operations, without repairing it in tests.
func TestClosingDeadlineRefreshesTimer(t *testing.T) {
	for _, operation := range []string{"answer", "withdraw", "delete"} {
		for _, later := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/later=%t", operation, later), func(t *testing.T) {
				var timer *fakeLiveTimer
				var delay time.Duration
				room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: func(d time.Duration, f func()) LiveTimer {
					delay = d
					timer = &fakeLiveTimer{callback: f}
					return timer
				}}})
				agent := mustAttachAgent(t, room, "question-timer")
				req := basicMessageRequest(room, "question-timer", []string{agent.Member.ID})
				req.QuestionBatch = sampleBatch(agent.Member.ID)
				var deletedChannel Channel
				if operation == "delete" {
					created, err := room.repo.CreateChannel(room.ctx, room.actor, "timer-delete", "timer-delete", "")
					if err != nil {
						t.Fatal(err)
					}
					deletedChannel = created.Channel
					req.ChannelID = deletedChannel.ID
				}
				within := int64(10000)
				req.ReplyWithinMS = &within
				sent, err := room.repo.SendMessage(room.ctx, room.actor, req)
				if err != nil {
					t.Fatal(err)
				}
				if later {
					next := basicMessageRequest(room, "later-deadline", []string{agent.Member.ID})
					ms := int64(20000)
					next.ReplyWithinMS = &ms
					if _, err := room.repo.SendMessage(room.ctx, room.actor, next); err != nil {
						t.Fatal(err)
					}
				}
				prior := timer
				if prior == nil || prior.stopped || delay != 10*time.Second {
					t.Fatalf("initial timer=%+v delay=%s", prior, delay)
				}
				if operation == "delete" {
					err = room.repo.DeleteChannel(room.ctx, room.actor, deletedChannel.ID, deletedChannel.Revision, nil)
					if err == nil {
						waitChannelPurge(t, room)
					}
				} else if operation == "withdraw" {
					_, err = room.repo.WithdrawQuestionBatch(room.ctx, room.actor, sent.Message.ID, "withdraw-timer")
				} else {
					_, err = room.repo.SubmitQuestionBatch(room.ctx, ActorFromSession(agent.Issued.Session), sent.Message.ID, "answer-timer", completeAnswers())
				}
				if err != nil {
					t.Fatal(err)
				}
				if !prior.stopped {
					t.Fatal("completed deadline timer remains armed")
				}
				if !later && room.repo.replyDeadlineTimer != nil {
					t.Fatal("timer remains without open work")
				}
				if later && (room.repo.replyDeadlineTimer == nil || timer.stopped || delay != 20*time.Second) {
					t.Fatalf("next timer=%+v delay=%s", timer, delay)
				}
			})
		}
	}
}

package chat

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

type idleRoom struct {
	*roomFixture
	host            HostRef
	hostActor       Actor
	sender, worker  AgentAttachment
	scheduler       *fakeLiveScheduler
	requestID       string
	deadlineSeconds int64
}

func newIdleRoom(t *testing.T, state string, sub *string, background int, within time.Duration) *idleRoom {
	t.Helper()
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	host, actor := installWorkerHost(t, room)
	ir := &idleRoom{roomFixture: room, host: host, hostActor: actor, scheduler: scheduler}
	ir.sender = mustAttachAgent(t, room, "idle-sender")
	ir.worker = mustAttachAgent(t, room, "idle-worker")
	ir.report(t, state, sub, background)
	withinMS := within.Milliseconds()
	request := basicMessageRequest(room, "idle-request", []string{ir.worker.Member.ID})
	request.ReplyFromMemberIDs = request.RecipientIDs
	request.ReplyWithinMS = &withinMS
	ir.requestID = mustSendAs(t, room, ir.sender, request)
	return ir
}

func mustSendAs(t *testing.T, room *roomFixture, from AgentAttachment, request SendMessageRequest) string {
	t.Helper()
	result, err := room.repo.SendMessage(room.ctx, ActorFromSession(from.Issued.Session), request)
	if err != nil {
		t.Fatal(err)
	}
	return result.Message.ID
}

func sp(s string) *string { return &s }

func (ir *idleRoom) report(t *testing.T, state string, sub *string, background int) {
	t.Helper()
	if _, err := ir.store.DB().Exec(`UPDATE plugin_service_sessions SET expires_at_us=?`, ir.clock.Now().Add(time.Hour).UnixMicro()); err != nil {
		t.Fatal(err)
	}
	err := ir.repo.PutWorkerReport(ir.ctx, ir.hostActor, ir.host, ir.worker.Member.ID, WorkerReport{
		Adapter: "claude-stream-json", State: state, SubState: sub, Limits: []RuntimeLimitWindow{}, BackgroundTasks: background,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (ir *idleRoom) pass(t *testing.T) {
	t.Helper()
	if err := ir.repo.ReconcileIdleReminders(ir.ctx); err != nil {
		t.Fatal(err)
	}
}

// idleMails returns the texts of Teamup mail whose text starts with prefix and
// that went to the given member's private channel.
func (ir *idleRoom) mails(t *testing.T, to string, prefix string) []string {
	t.Helper()
	rows, err := ir.store.DB().Query(`SELECT m.content_text FROM messages m JOIN channels c ON c.channel_id=m.channel_id WHERE c.private_member_id=? AND m.regarding_message_id=? AND m.content_text LIKE ? ESCAPE '\' ORDER BY m.accepted_sequence`, to, ir.requestID, strings.NewReplacer(`%`, `\%`, `_`, `\_`).Replace(prefix)+"%")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func (ir *idleRoom) reminders(t *testing.T) []string {
	return ir.mails(t, ir.worker.Member.ID, "Idle with a reply owed")
}
func (ir *idleRoom) notices(t *testing.T) []string {
	return ir.mails(t, ir.sender.Member.ID, ir.worker.Member.DisplayName+" is still idle")
}
func (ir *idleRoom) stoppedNotices(t *testing.T) []string {
	return ir.mails(t, ir.sender.Member.ID, ir.worker.Member.DisplayName+" is stopped")
}

func (ir *idleRoom) wantCounts(t *testing.T, when string, reminders, notices int) {
	t.Helper()
	if got := len(ir.reminders(t)); got != reminders {
		t.Fatalf("%s: %d reminders, want %d", when, got, reminders)
	}
	if got := len(ir.notices(t)); got != notices {
		t.Fatalf("%s: %d notices, want %d", when, got, notices)
	}
}

const day = 24 * time.Hour

// A-1 (I-1, I-3, I-4): one reminder after 15 minutes, one notice 5 minutes
// later, nothing more; the texts are the specified ones.
func TestIdleReminderThenNoticeOnce(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(15*time.Minute - time.Second)
	ir.pass(t)
	ir.wantCounts(t, "before 15 min", 0, 0)
	ir.clock.Advance(time.Second)
	ir.pass(t)
	ir.wantCounts(t, "at 15 min", 1, 0)
	due := testEpoch.Add(day).UTC().Format(time.RFC3339)
	want := fmt.Sprintf("Idle with a reply owed to %s for message %s, due %s: message idle-request\nIf you're waiting on work, run it as a background task your app tracks, so it wakes you.", ir.sender.Member.DisplayName, ir.requestID, due)
	if got := ir.reminders(t)[0]; got != want {
		t.Fatalf("reminder = %q\nwant %q", got, want)
	}
	ir.clock.Advance(5*time.Minute - time.Second)
	ir.pass(t)
	ir.wantCounts(t, "before notice", 1, 0)
	ir.clock.Advance(time.Second)
	ir.pass(t)
	ir.wantCounts(t, "at notice", 1, 1)
	wantNotice := fmt.Sprintf("%s is still idle and hasn't replied to message %s, due %s: message idle-request", ir.worker.Member.DisplayName, ir.requestID, due)
	if got := ir.notices(t)[0]; got != wantNotice {
		t.Fatalf("notice = %q\nwant %q", got, wantNotice)
	}
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "an hour later", 1, 1)
	// I-7: the idle mails change no reply state.
	assertCountArgs(t, ir.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND member_id=? AND reply_state IS NULL AND open_reply_by_us IS NOT NULL`, 1, ir.requestID, ir.worker.Member.ID)
}

// A-2 (I-1): background work keeps the member from being quiet; the reminder
// counts from the report that made it quiet.
func TestIdleBackgroundWorkDelaysReminder(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 2, day)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "background hour", 0, 0)
	ir.report(t, "running", sp("idle"), 0)
	ir.clock.Advance(15*time.Minute - time.Second)
	ir.pass(t)
	ir.wantCounts(t, "before 15 min of quiet", 0, 0)
	ir.clock.Advance(time.Second)
	ir.pass(t)
	ir.wantCounts(t, "15 min of quiet", 1, 0)
}

// Further reports that leave the member quiet don't restart its quiet time.
func TestIdleQuietStartSurvivesRepeatedQuietReports(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	for i := 0; i < 4; i++ {
		ir.clock.Advance(4 * time.Minute)
		ir.report(t, "running", sp("idle"), 0)
	}
	ir.pass(t)
	ir.wantCounts(t, "16 min", 1, 0)
}

// A-3 (I-4): the reminder's own wake (a busy turn) doesn't cancel the notice:
// idle again without a reply, the sender is told once; no second reminder.
func TestIdleNoticeSurvivesBusyTurnAfterReminder(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(15 * time.Minute)
	ir.pass(t)
	ir.wantCounts(t, "reminded", 1, 0)
	ir.clock.Advance(time.Minute)
	ir.report(t, "running", sp("busy"), 0)
	ir.clock.Advance(2 * time.Minute)
	ir.report(t, "running", sp("idle"), 0)
	ir.pass(t)
	ir.wantCounts(t, "idle again before the notice time", 1, 0)
	ir.clock.Advance(2 * time.Minute) // 5 min past the reminder
	ir.pass(t)
	ir.wantCounts(t, "5 min past the reminder", 1, 1)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "an hour later", 1, 1)
}

// A busy member at the notice time gets its notice once it is quiet.
func TestIdleNoticeWaitsForQuietAfterNoticeTime(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(15 * time.Minute)
	ir.pass(t)
	ir.report(t, "running", sp("busy"), 0)
	ir.clock.Advance(10 * time.Minute)
	ir.pass(t)
	ir.wantCounts(t, "busy past the notice time", 1, 0)
	ir.report(t, "running", sp("idle"), 0)
	ir.clock.Advance(time.Millisecond)
	ir.scheduler.Fire(ir.scheduler.Count() - 1)
	ir.wantCounts(t, "quiet again", 1, 1)
}

// I-4: busy, then a reply closes the receipt: no notice.
func TestIdleReplyDuringBusyTurnSuppressesNotice(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(15 * time.Minute)
	ir.pass(t)
	ir.report(t, "running", sp("busy"), 0)
	ir.clock.Advance(time.Minute)
	ir.worker = mustAttachAgent(t, ir.roomFixture, "idle-worker") // a fresh session; the first has expired
	reply := basicMessageRequest(ir.roomFixture, "idle-reply", []string{ir.sender.Member.ID})
	reply.ContentText = "Completed " + ir.requestID + " (" + ir.requestID + ")"
	mustSendAs(t, ir.roomFixture, ir.worker, reply)
	ir.report(t, "running", sp("idle"), 0)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "after the reply", 1, 0)
}

// A-4 (I-2): a reply before the reminder is due leaves nothing to remind.
func TestIdleReplyEndsReminder(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(time.Minute)
	reply := basicMessageRequest(ir.roomFixture, "idle-reply", []string{ir.sender.Member.ID})
	reply.ContentText = "Completed " + ir.requestID + " (" + ir.requestID + ")"
	mustSendAs(t, ir.roomFixture, ir.worker, reply)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "after reply", 0, 0)
}

// A-5 (I-7): when the deadline passes first, only section 11's mail is sent.
func TestIdleDeadlineFirstSendsOnlyDeadlineMail(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, 10*time.Minute)
	ir.clock.Advance(10 * time.Minute)
	if err := ir.repo.ReconcileReplyDeadlines(ir.ctx); err != nil {
		t.Fatal(err)
	}
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "after the deadline", 0, 0)
	assertString(t, ir.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, "reminded", ir.requestID, ir.worker.Member.ID)
}

// A-6 (I-5, I-6): a stopped worker's sender is told once after 15 minutes and
// the worker is not reminded; limited, recovering, starting and paused
// members are left alone.
func TestIdleStoppedTellsSenderOnce(t *testing.T) {
	ir := newIdleRoom(t, "stopped", nil, 0, day)
	ir.clock.Advance(15*time.Minute - time.Second)
	ir.pass(t)
	if got := len(ir.stoppedNotices(t)); got != 0 {
		t.Fatalf("%d texts before 15 min", got)
	}
	ir.clock.Advance(time.Second)
	ir.pass(t)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	got := ir.stoppedNotices(t)
	due := testEpoch.Add(day).UTC().Format(time.RFC3339)
	want := fmt.Sprintf("%s is stopped and hasn't replied to message %s, due %s: message idle-request", ir.worker.Member.DisplayName, ir.requestID, due)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("stopped texts = %q, want [%q]", got, want)
	}
	ir.wantCounts(t, "stopped", 0, 0)
}

func TestIdleNeedsYouTellsSenderWithReason(t *testing.T) {
	ir := newIdleRoom(t, "starting", nil, 0, day)
	reason := "Sign in again"
	if err := ir.repo.PutWorkerReport(ir.ctx, ir.hostActor, ir.host, ir.worker.Member.ID, WorkerReport{Adapter: "claude-stream-json", State: "needs_you", Reason: &reason, Limits: []RuntimeLimitWindow{}}); err != nil {
		t.Fatal(err)
	}
	ir.clock.Advance(15 * time.Minute)
	ir.pass(t)
	got := ir.mails(t, ir.sender.Member.ID, ir.worker.Member.DisplayName+" is needs attention: Sign in again and hasn't replied")
	if len(got) != 1 {
		t.Fatalf("needs attention texts = %q", got)
	}
}

func TestIdleLeavesOtherStatesAndPausedMembersAlone(t *testing.T) {
	for _, state := range []string{"starting", "recovering", "limited"} {
		t.Run(state, func(t *testing.T) {
			ir := newIdleRoom(t, "running", sp("idle"), 0, day)
			report := WorkerReport{Adapter: "claude-stream-json", State: state, Limits: []RuntimeLimitWindow{}}
			if state == "limited" {
				resumes := testEpoch.Add(2 * day)
				report.ResumesAt = &resumes
			}
			if err := ir.repo.PutWorkerReport(ir.ctx, ir.hostActor, ir.host, ir.worker.Member.ID, report); err != nil {
				t.Fatal(err)
			}
			ir.clock.Advance(2 * time.Hour)
			ir.pass(t)
			ir.wantCounts(t, state, 0, 0)
			if got := len(ir.stoppedNotices(t)); got != 0 {
				t.Fatalf("%d stopped texts", got)
			}
		})
	}
	t.Run("paused", func(t *testing.T) {
		ir := newIdleRoom(t, "running", sp("idle"), 0, day)
		if _, err := ir.store.DB().Exec(`UPDATE agent_members SET mail_paused=1 WHERE member_id=?`, ir.worker.Member.ID); err != nil {
			t.Fatal(err)
		}
		ir.clock.Advance(2 * time.Hour)
		ir.pass(t)
		ir.wantCounts(t, "paused", 0, 0)
	})
	t.Run("dismissed", func(t *testing.T) {
		ir := newIdleRoom(t, "running", sp("idle"), 0, day)
		if _, err := ir.store.DB().Exec(`UPDATE members SET status='dismissed',dismissed_at_us=? WHERE member_id=?`, ir.clock.Now().UnixMicro(), ir.worker.Member.ID); err != nil {
			t.Fatal(err)
		}
		ir.clock.Advance(2 * time.Hour)
		ir.pass(t)
		ir.wantCounts(t, "dismissed", 0, 0)
	})
	t.Run("session without a worker", func(t *testing.T) {
		scheduler := &fakeLiveScheduler{}
		room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
		sender, recipient := mustAttachAgent(t, room, "plain-sender"), mustAttachAgent(t, room, "plain-recipient")
		within := day.Milliseconds()
		request := basicMessageRequest(room, "plain-request", []string{recipient.Member.ID})
		request.ReplyFromMemberIDs, request.ReplyWithinMS = request.RecipientIDs, &within
		mustSendAs(t, room, sender, request)
		room.clock.Advance(2 * time.Hour)
		if err := room.repo.ReconcileIdleReminders(room.ctx); err != nil {
			t.Fatal(err)
		}
		assertCount(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id IS NOT NULL`, 0)
	})
}

// A-7 (I-9): a setting change re-times a waiting reminder and notice.
func TestIdleSettingsAreLive(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	timers := ir.scheduler.Count()
	ir.repo.settings.UpdateForTest(func(s *settings.Settings) { s.IdleReminderAfterMS, s.IdleNoticeAfterMS = 60000, 120000 })
	if ir.scheduler.Count() <= timers {
		t.Fatal("changing the setting did not re-arm the idle timer")
	}
	ir.clock.Advance(time.Minute)
	ir.pass(t)
	ir.wantCounts(t, "1 min", 1, 0)
	ir.clock.Advance(2 * time.Minute)
	ir.pass(t)
	ir.wantCounts(t, "3 min", 1, 1)
}

// I-8: reminded state is in memory; after a restart one more of each at most.
func TestIdleStateIsNotDurable(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(15 * time.Minute)
	ir.pass(t)
	ir.repo.idleMarks, ir.repo.idleQuietSince = nil, nil // a restart
	ir.pass(t)
	ir.wantCounts(t, "after restart", 2, 0)
	ir.pass(t)
	ir.wantCounts(t, "second pass", 2, 0)
}

// I-10 (A-10): the pass reads open deadlines through the existing index.
func TestIdleCandidateQueryUsesOpenDeadlineIndex(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	rows, err := ir.store.DB().Query("EXPLAIN QUERY PLAN " + idleCandidatesQuery)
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
	if !strings.Contains(strings.Join(plan, "\n"), "message_receipts_open_deadline") {
		t.Fatalf("plan does not use the index:\n%s", strings.Join(plan, "\n"))
	}
	var _ *sql.DB
}

func TestIdleWorkerReportBackgroundTasksIsPartOfTheChangeKey(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	count := func() int {
		var n int
		if err := ir.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE event_type='worker.state'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	ir.report(t, "running", sp("idle"), 0)
	if count() != before {
		t.Fatal("an identical report produced a hint")
	}
	ir.report(t, "running", sp("idle"), 3)
	if count() != before+1 {
		t.Fatal("a change of the count alone produced no hint")
	}
}

func (ir *idleRoom) reportWithModel(t *testing.T, state string, sub *string, model string) {
	t.Helper()
	if _, err := ir.store.DB().Exec(`UPDATE plugin_service_sessions SET expires_at_us=?`, ir.clock.Now().Add(time.Hour).UnixMicro()); err != nil {
		t.Fatal(err)
	}
	err := ir.repo.PutWorkerReport(ir.ctx, ir.hostActor, ir.host, ir.worker.Member.ID, WorkerReport{
		Adapter: "claude-stream-json", State: state, SubState: sub, Model: &model, Limits: []RuntimeLimitWindow{},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// F-1: a further report in the same state doesn't restart the wait, for a
// stopped worker and for a quiet one, also after a restart.
func TestIdleWaitSurvivesRepeatedSameStateReports(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   string
		sub     *string
		restart bool
	}{
		{"stopped", "stopped", nil, false},
		{"stopped after restart", "stopped", nil, true},
		{"quiet after restart", "running", sp("idle"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir := newIdleRoom(t, tc.state, tc.sub, 0, day)
			if tc.restart {
				ir.repo.idleMarks, ir.repo.idleQuietSince = nil, nil
				ir.repo.mu.Lock()
				ir.repo.scheduleIdlePass()
				ir.repo.mu.Unlock()
			}
			for i := 0; i < 2; i++ {
				ir.clock.Advance(5 * time.Minute)
				ir.reportWithModel(t, tc.state, tc.sub, fmt.Sprintf("model-%d", i))
			}
			ir.clock.Advance(5 * time.Minute)
			ir.pass(t)
			if tc.state == "stopped" {
				if got := len(ir.stoppedNotices(t)); got != 1 {
					t.Fatalf("%d stopped texts at 15 min, want 1", got)
				}
			} else {
				ir.wantCounts(t, "15 min", 1, 0)
			}
		})
	}
}

// The wait counts from the later of the quiet start and the receipt's admission.
func TestIdleWaitCountsFromAdmissionWhenLater(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(10 * time.Minute)
	ir.sender = mustAttachAgent(t, ir.roomFixture, "idle-sender") // a fresh session; the first has expired
	withinMS := day.Milliseconds()
	second := basicMessageRequest(ir.roomFixture, "idle-request-2", []string{ir.worker.Member.ID})
	second.ReplyFromMemberIDs, second.ReplyWithinMS = second.RecipientIDs, &withinMS
	secondID := mustSendAs(t, ir.roomFixture, ir.sender, second)
	count := func(id string) int {
		var n int
		if err := ir.store.DB().QueryRow(`SELECT count(*) FROM messages WHERE regarding_message_id=? AND content_text LIKE 'Idle with a reply owed%'`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ir.clock.Advance(5 * time.Minute)
	ir.pass(t)
	if count(ir.requestID) != 1 || count(secondID) != 0 {
		t.Fatalf("at 15 min: first %d second %d", count(ir.requestID), count(secondID))
	}
	ir.clock.Advance(9*time.Minute + 59*time.Second)
	ir.pass(t)
	if count(secondID) != 0 {
		t.Fatal("the later request was reminded before 15 min after its admission")
	}
	ir.clock.Advance(time.Second)
	ir.pass(t)
	if count(secondID) != 1 {
		t.Fatal("the later request was not reminded 15 min after its admission")
	}
}

// A report that makes the member quiet arms the timer by itself: the reminder
// arrives when the timer fires, with no explicit pass.
func TestIdleTimerAloneDeliversReminder(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("busy"), 0, day)
	ir.report(t, "running", sp("idle"), 0)
	ir.clock.Advance(15 * time.Minute)
	ir.scheduler.Fire(ir.scheduler.Count() - 1)
	ir.wantCounts(t, "timer", 1, 0)
}

// I-4: a member that is stopped at the notice time gets the third text, at
// the reminder plus the notice wait (not later, from the stop plus the reminder wait).
func TestIdleNoticeForWorkerStoppedAfterReminder(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(15 * time.Minute)
	ir.pass(t)
	ir.clock.Advance(time.Minute)
	ir.report(t, "stopped", nil, 0)
	ir.clock.Advance(5*time.Minute - time.Minute - time.Second)
	ir.pass(t)
	if got := len(ir.stoppedNotices(t)); got != 0 {
		t.Fatalf("%d stopped texts before reminder+notice wait", got)
	}
	ir.clock.Advance(time.Second)
	ir.pass(t)
	if got := len(ir.stoppedNotices(t)); got != 1 {
		t.Fatalf("%d stopped texts at reminder+notice wait, want 1", got)
	}
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	if got := len(ir.stoppedNotices(t)); got != 1 {
		t.Fatalf("%d stopped texts an hour later, want 1", got)
	}
	ir.wantCounts(t, "stopped", 1, 0)
}

func (ir *idleRoom) setSwitches(remind, notice bool) {
	ir.repo.settings.UpdateForTest(func(s *settings.Settings) { s.IdleReminder, s.IdleNotice = remind, notice })
}

// AT-500 A-2 (B-1, B-2): with the reminder off no reminder goes, and the
// sender's notice goes once, idle_notice_after_ms (5 minutes) after the
// quiet start rather than after a reminder.
func TestIdleReminderOffSendsNoReminderAndNoticeFromQuietStart(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.setSwitches(false, true)
	ir.clock.Advance(5*time.Minute - time.Second)
	ir.pass(t)
	ir.wantCounts(t, "before notice time", 0, 0)
	ir.clock.Advance(time.Second)
	ir.pass(t)
	ir.wantCounts(t, "at quiet start + notice wait", 0, 1)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "an hour later", 0, 1)
}

// AT-500 A-3 (B-2, B-3): with the notice off the reminder goes as today and
// no mail goes to the sender, for a quiet member or a stopped one.
func TestIdleNoticeOffSendsOnlyTheReminder(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.setSwitches(true, false)
	ir.clock.Advance(15 * time.Minute)
	ir.pass(t)
	ir.wantCounts(t, "at reminder", 1, 0)
	ir.clock.Advance(day / 2)
	ir.pass(t)
	ir.wantCounts(t, "much later", 1, 0)

	stopped := newIdleRoom(t, "stopped", nil, 0, day)
	stopped.setSwitches(true, false)
	stopped.clock.Advance(day / 2)
	stopped.pass(t)
	if got := len(stopped.stoppedNotices(t)); got != 0 {
		t.Fatalf("%d stopped texts with the notice off", got)
	}
}

// AT-500 B-3: a stopped member's text waits the notice wait while reminders
// are off, and the reminder wait while they are on.
func TestIdleStoppedTextWaitFollowsReminderSwitch(t *testing.T) {
	ir := newIdleRoom(t, "stopped", nil, 0, day)
	ir.setSwitches(false, true)
	ir.clock.Advance(5 * time.Minute)
	ir.pass(t)
	if got := len(ir.stoppedNotices(t)); got != 1 {
		t.Fatalf("%d stopped texts at the notice wait with reminders off, want 1", got)
	}
	on := newIdleRoom(t, "stopped", nil, 0, day)
	on.clock.Advance(5 * time.Minute)
	on.pass(t)
	if got := len(on.stoppedNotices(t)); got != 0 {
		t.Fatalf("%d stopped texts at 5 minutes with reminders on, want 0", got)
	}
}

// AT-500 A-5 (B-4): a receipt quiet past its reminder point with the switch
// off gets its reminder once at the pass after the switch goes on.
func TestIdleReminderSwitchedOnLiveSendsOnce(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.setSwitches(false, false)
	ir.clock.Advance(20 * time.Minute)
	ir.pass(t)
	ir.wantCounts(t, "both off", 0, 0)
	ir.setSwitches(true, false)
	ir.pass(t)
	ir.wantCounts(t, "reminder switched on", 1, 0)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "a later pass", 1, 0)
	// Turning the notice on later sends it once, for the receipt already past its point.
	ir.setSwitches(true, true)
	ir.pass(t)
	ir.wantCounts(t, "notice switched on", 1, 1)
	ir.pass(t)
	ir.wantCounts(t, "pass after the notice", 1, 1)
}

// AT-500 B-4: a sent notice leaves an unsent reminder available once the
// reminder switch goes on; a later pass changes neither total.
func TestIdleSentNoticeDoesNotSuppressNewlyEnabledReminder(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.setSwitches(false, true)
	ir.clock.Advance(5 * time.Minute)
	ir.pass(t)
	ir.wantCounts(t, "notice sent, reminders off", 0, 1)
	ir.clock.Advance(15 * time.Minute)
	ir.setSwitches(true, true)
	ir.pass(t)
	ir.wantCounts(t, "reminders switched on", 1, 1)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "a later pass", 1, 1)
}

// AT-500 B-4: turning a switch off stops mails not yet sent; with both off the
// idle timer is not armed.
func TestIdleSwitchedOffStopsPendingMailsAndTimer(t *testing.T) {
	ir := newIdleRoom(t, "running", sp("idle"), 0, day)
	ir.clock.Advance(14 * time.Minute)
	ir.pass(t)
	ir.setSwitches(false, false)
	ir.clock.Advance(time.Hour)
	ir.pass(t)
	ir.wantCounts(t, "both off", 0, 0)
	if ir.repo.idleTimer != nil {
		t.Fatal("idle timer still armed with both switches off")
	}
}

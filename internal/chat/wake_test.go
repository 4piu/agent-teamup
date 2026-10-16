package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

// reminderScheduler records the reminder timers (by interval) apart from any
// other live timer, and fires them on demand.
type reminderScheduler struct {
	mu       sync.Mutex
	interval time.Duration
	pending  []func()
	other    []*fakeLiveTimer
}

func (scheduler *reminderScheduler) AfterFunc(delay time.Duration, callback func()) LiveTimer {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	timer := &fakeLiveTimer{callback: callback}
	if delay == scheduler.interval {
		scheduler.pending = append(scheduler.pending, callback)
	} else {
		scheduler.other = append(scheduler.other, timer)
	}
	return timer
}

// fireAll runs every reminder armed so far, including stopped ones, to model
// callbacks already queued when their timer stopped.
func (scheduler *reminderScheduler) fireAll() int {
	scheduler.mu.Lock()
	callbacks := scheduler.pending
	scheduler.pending = nil
	scheduler.mu.Unlock()
	for _, callback := range callbacks {
		callback()
	}
	return len(callbacks)
}

func mustWakeExec(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	if _, err := db.Exec(statement); err != nil {
		t.Fatal(err)
	}
}

type wakeRoom struct {
	*roomFixture
	scheduler *reminderScheduler
	agent     AgentAttachment
	stream    LiveRegistration
}

func newWakeRoom(t *testing.T, reminder time.Duration) *wakeRoom {
	t.Helper()
	selected := settings.Defaults()
	selected.WakeReminderIntervalMS = reminder.Milliseconds()
	selected.WakeCoalesceMS = 0
	scheduler := &reminderScheduler{interval: reminder}
	room := newRoomFixtureWithConfig(t, Config{Settings: &selected, Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	agent := mustAttachAgent(t, room, "wake-agent")
	stream, _, err := room.repo.RegisterLive(room.ctx, agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.repo.UnregisterLive(stream) })
	return &wakeRoom{roomFixture: room, scheduler: scheduler, agent: agent, stream: stream}
}

func (room *wakeRoom) wakes(t *testing.T) []MailboxWake {
	t.Helper()
	events, err := room.repo.DrainLive(room.stream)
	if err != nil {
		t.Fatal(err)
	}
	var wakes []MailboxWake
	for _, event := range events {
		if event.Kind == "mailbox.wake" {
			wakes = append(wakes, *event.Wake)
		}
	}
	return wakes
}

func (room *wakeRoom) send(t *testing.T, key, priority string) SendMessageResult {
	t.Helper()
	request := basicMessageRequest(room.roomFixture, key, []string{room.agent.Member.ID})
	request.Priority = priority
	return mustSend(t, room.roomFixture, request)
}

func (room *wakeRoom) sendFrom(t *testing.T, sender AgentAttachment, key, priority string) (SendMessageResult, error) {
	t.Helper()
	request := basicMessageRequest(room.roomFixture, key, []string{room.agent.Member.ID})
	request.Priority = priority
	return room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), request)
}

func (scheduler *reminderScheduler) fireOther(index int) {
	scheduler.mu.Lock()
	callback := scheduler.other[index].callback
	scheduler.mu.Unlock()
	callback()
}

func TestLowReminderCoverage(t *testing.T) {
	room := newWakeRoom(t, time.Minute)
	room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
	sender := mustAttachAgent(t, room.roomFixture, "low-sender")
	low, err := room.sendFrom(t, sender, "low", "low")
	if err != nil || len(room.wakes(t)) != 0 {
		t.Fatalf("low admission woke: %v", err)
	}
	room.repo.mu.Lock()
	room.repo.resetWakeLocked(room.ctx, room.agent.Member.ID, WakeReasonReset)
	room.repo.mu.Unlock()
	if wakes := room.wakes(t); len(wakes) != 0 {
		t.Fatalf("not-due low reset woke=%+v", wakes)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", 1)
	room.clock.Advance(time.Minute)
	if fired := room.scheduler.fireAll(); fired != 1 {
		t.Fatalf("reminders=%d", fired)
	}
	if wakes := room.wakes(t); len(wakes) != 1 || wakes[0].Kind != WakeNormal || wakes[0].Reason != WakeReasonReminder {
		t.Fatalf("low reminder=%+v", wakes)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE message_id='"+low.Message.ID+"' AND low_woken=1", 1)
}

func TestLowCoveredByReadDoesNotWakeLater(t *testing.T) {
	room := newWakeRoom(t, time.Minute)
	room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
	sender := mustAttachAgent(t, room.roomFixture, "read-cover-sender")
	if _, err := room.sendFrom(t, sender, "read-covered", "low"); err != nil {
		t.Fatal(err)
	}
	page := room.readInbox(t)
	if len(page.Messages) != 1 {
		t.Fatalf("inbox=%+v", page)
	}
	room.clock.Advance(time.Minute)
	room.scheduler.fireAll()
	if wakes := room.wakes(t); len(wakes) != 0 {
		t.Fatalf("covered low woke=%+v", wakes)
	}
	if fired := room.scheduler.fireAll(); fired != 0 {
		t.Fatalf("covered low kept reminder armed: %d", fired)
	}
}

func TestLowReadCoverageIsItemScopedAndFailsClosed(t *testing.T) {
	room := newWakeRoom(t, time.Minute)
	room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
	sender := mustAttachAgent(t, room.roomFixture, "scoped-read-sender")
	for _, key := range []string{"scoped-1", "scoped-2", "scoped-3"} {
		if _, err := room.sendFrom(t, sender, key, "low"); err != nil {
			t.Fatal(err)
		}
	}
	page, err := room.repo.ListInbox(room.ctx, room.agent.Member.ID, InboxFilter{Limit: 1})
	if err != nil || len(page.Messages) != 1 {
		t.Fatalf("paged inbox=%+v, %v", page, err)
	}
	first := page.Messages[0].ID
	if err := room.repo.NoteInboxRead(room.ctx, room.agent.Member.ID, room.agent.Issued.Session.ID, []string{first}); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE priority='low' AND low_woken=1", 1)
	second := page.Messages[0].ID
	all, err := room.repo.ListInbox(room.ctx, room.agent.Member.ID, InboxFilter{})
	if err != nil || len(all.Messages) != 3 {
		t.Fatalf("full inbox=%+v, %v", all, err)
	}
	second = all.Messages[1].ID
	if _, err := room.repo.GetMessageFor(room.ctx, room.agent.Member.ID, second); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.NoteInboxRead(room.ctx, room.agent.Member.ID, room.agent.Issued.Session.ID, []string{second}); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE priority='low' AND low_woken=1", 2)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE priority='low' AND low_woken=0", 1)

	mustWakeExec(t, room.store.DB(), `CREATE TRIGGER fail_low_cover BEFORE UPDATE OF low_woken ON mailbox_entries BEGIN SELECT RAISE(ABORT, 'cover failed'); END`)
	if err := room.repo.NoteInboxRead(room.ctx, room.agent.Member.ID, room.agent.Issued.Session.ID, []string{all.Messages[2].ID}); err == nil {
		t.Fatal("failed durable read coverage reported success")
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE priority='low' AND low_woken=0", 1)
}

func TestLowWakeClaimFailureDoesNotEmit(t *testing.T) {
	room := newWakeRoom(t, time.Minute)
	room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
	sender := mustAttachAgent(t, room.roomFixture, "claim-failure-sender")
	if _, err := room.sendFrom(t, sender, "claim-failure", "low"); err != nil {
		t.Fatal(err)
	}
	mustWakeExec(t, room.store.DB(), `CREATE TRIGGER fail_low_claim BEFORE UPDATE OF low_woken ON mailbox_entries BEGIN SELECT RAISE(ABORT, 'claim failed'); END`)
	room.clock.Advance(time.Minute)
	room.scheduler.fireAll()
	if wakes := room.wakes(t); len(wakes) != 0 {
		t.Fatalf("wake emitted without durable claim: %+v", wakes)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE priority='low' AND low_woken=0", 1)
	mustWakeExec(t, room.store.DB(), `DROP TRIGGER fail_low_claim`)
	room.repo.mu.Lock()
	room.repo.resetWakeLocked(room.ctx, room.agent.Member.ID, WakeReasonReset)
	room.repo.mu.Unlock()
	if wakes := room.wakes(t); len(wakes) != 1 || wakes[0].Kind != WakeNormal {
		t.Fatalf("retry after claim failure=%+v", wakes)
	}
}

func TestLowWakeOverflowDoesNotClaimCoverage(t *testing.T) {
	room := newWakeRoom(t, time.Minute)
	room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
	room.repo.live.mu.Lock()
	room.repo.live.config.MaxBufferEvents = 1
	room.repo.live.mu.Unlock()
	room.send(t, "fill-buffer", "normal")
	sender := mustAttachAgent(t, room.roomFixture, "overflow-low-sender")
	if _, err := room.sendFrom(t, sender, "overflow-low", "low"); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Minute)
	room.scheduler.fireAll()
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE priority='low' AND low_woken=0", 1)
}

func TestHumanLowDoesNotBypassDeferral(t *testing.T) {
	room := newWakeRoom(t, time.Minute)
	room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
	room.send(t, "human-low", "low")
	if wakes := room.wakes(t); len(wakes) != 0 {
		t.Fatalf("human low woke on admission: %+v", wakes)
	}
	room.clock.Advance(time.Minute)
	room.scheduler.fireAll()
	if wakes := room.wakes(t); len(wakes) != 1 || wakes[0].Kind != WakeNormal {
		t.Fatalf("due human low wake=%+v", wakes)
	}
}

func TestLowOfflineAndPausedResetOnlyWhenOverdue(t *testing.T) {
	t.Run("registration", func(t *testing.T) {
		room := newWakeRoom(t, time.Minute)
		room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
		sender := mustAttachAgent(t, room.roomFixture, "offline-low-sender")
		room.repo.UnregisterLive(room.stream)
		if _, err := room.sendFrom(t, sender, "offline-low", "low"); err != nil {
			t.Fatal(err)
		}
		early, _, err := room.repo.RegisterLive(room.ctx, room.agent.Issued.Handle)
		if err != nil {
			t.Fatal(err)
		}
		if wakes, _ := room.repo.DrainLive(early); len(wakes) != 0 {
			t.Fatalf("early registration woke: %+v", wakes)
		}
		room.repo.UnregisterLive(early)
		mustWakeExec(t, room.store.DB(), `UPDATE messages SET created_at_us=created_at_us-60000000 WHERE priority='low'`)
		due, _, err := room.repo.RegisterLive(room.ctx, room.agent.Issued.Handle)
		if err != nil {
			t.Fatal(err)
		}
		defer room.repo.UnregisterLive(due)
		events, err := room.repo.DrainLive(due)
		if err != nil || len(events) != 1 || events[0].Wake == nil || events[0].Wake.Reason != WakeReasonReset {
			t.Fatalf("due registration=%+v, %v", events, err)
		}
	})
	t.Run("unpause-not-due", func(t *testing.T) {
		room := newWakeRoom(t, time.Minute)
		room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
		sender := mustAttachAgent(t, room.roomFixture, "paused-low-sender")
		actor := installManagedServiceFixture(t, room.roomFixture)
		if _, err := room.repo.ManagedFence(room.ctx, actor, room.agent.Member.ID, ManagedFenceRequest{OperationToken: "low-pause"}); err != nil {
			t.Fatal(err)
		}
		if _, err := room.sendFrom(t, sender, "paused-low", "low"); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.ManagedRelease(room.ctx, actor, room.agent.Member.ID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "low-pause"}); err != nil {
			t.Fatal(err)
		}
		if wakes := room.wakes(t); len(wakes) != 0 {
			t.Fatalf("early unpause woke: %+v", wakes)
		}
	})
	t.Run("unpause-due", func(t *testing.T) {
		room := newWakeRoom(t, time.Minute)
		room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
		sender := mustAttachAgent(t, room.roomFixture, "paused-due-low-sender")
		actor := installManagedServiceFixture(t, room.roomFixture)
		if _, err := room.repo.ManagedFence(room.ctx, actor, room.agent.Member.ID, ManagedFenceRequest{OperationToken: "low-pause-due"}); err != nil {
			t.Fatal(err)
		}
		if _, err := room.sendFrom(t, sender, "paused-due-low", "low"); err != nil {
			t.Fatal(err)
		}
		mustWakeExec(t, room.store.DB(), `UPDATE messages SET created_at_us=created_at_us-60000000 WHERE priority='low'`)
		if _, err := room.repo.ManagedRelease(room.ctx, actor, room.agent.Member.ID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "low-pause-due"}); err != nil {
			t.Fatal(err)
		}
		if wakes := room.wakes(t); len(wakes) != 1 || wakes[0].Reason != WakeReasonReset {
			t.Fatalf("due unpause=%+v", wakes)
		}
	})
}

func TestLowReminderDisabledWaitsForCoveringWake(t *testing.T) {
	room := newWakeRoom(t, 0)
	room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
	sender := mustAttachAgent(t, room.roomFixture, "disabled-low-sender")
	if _, err := room.sendFrom(t, sender, "disabled-low", "low"); err != nil {
		t.Fatal(err)
	}
	if fired := room.scheduler.fireAll(); fired != 0 {
		t.Fatalf("disabled reminder armed %d timers", fired)
	}
	if wakes := room.wakes(t); len(wakes) != 0 {
		t.Fatalf("disabled low woke: %+v", wakes)
	}
	room.send(t, "cover-low", "normal")
	if wakes := room.wakes(t); len(wakes) != 1 {
		t.Fatalf("covering wake=%+v", wakes)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE priority='low' AND low_woken=1", 1)
}

func TestLowRestartUsesDurableCreatedAtExactlyOnce(t *testing.T) {
	room := newWakeRoom(t, time.Minute)
	room.repo.settings.LowWakeAfterMS = time.Minute.Milliseconds()
	sender := mustAttachAgent(t, room.roomFixture, "restart-low-sender")
	if _, err := room.sendFrom(t, sender, "restart-low", "low"); err != nil {
		t.Fatal(err)
	}
	mustWakeExec(t, room.store.DB(), `UPDATE messages SET created_at_us=created_at_us-60000000 WHERE priority='low'`)
	selected := room.repo.settings
	scheduler := &reminderScheduler{interval: time.Minute}
	restarted, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock, Settings: &selected, Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := restarted.ReattachAgentSession(room.ctx, testAgentRequest("wake-agent"))
	if err != nil {
		t.Fatal(err)
	}
	stream, _, err := restarted.RegisterLive(room.ctx, replacement.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.UnregisterLive(stream)
	events, err := restarted.DrainLive(stream)
	if err != nil || len(events) != 1 || events[0].Wake == nil || events[0].Wake.Reason != WakeReasonReset {
		t.Fatalf("restart wake=%+v, %v", events, err)
	}
	restarted.UnregisterLive(stream)
	again, _, err := restarted.RegisterLive(room.ctx, replacement.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.UnregisterLive(again)
	if events, err := restarted.DrainLive(again); err != nil || len(events) != 0 {
		t.Fatalf("restart repeated low wake=%+v, %v", events, err)
	}
}

func TestNormalWakeCoalesceAndHumanBypass(t *testing.T) {
	room := newWakeRoom(t, 0)
	room.repo.settings.WakeCoalesceMS = 1000
	sender := mustAttachAgent(t, room.roomFixture, "coalesce-sender")
	for _, key := range []string{"coalesce-1", "coalesce-2", "coalesce-3"} {
		if _, err := room.sendFrom(t, sender, key, "normal"); err != nil {
			t.Fatal(err)
		}
	}
	if wakes := room.wakes(t); len(wakes) != 0 {
		t.Fatalf("coalesce emitted early=%+v", wakes)
	}
	room.scheduler.fireOther(0)
	if wakes := room.wakes(t); len(wakes) != 1 || wakes[0].UnreadTotal != 3 {
		t.Fatalf("coalesced wakes=%+v", wakes)
	}
	room.readInbox(t)
	room.send(t, "human-bypass", "normal")
	if wakes := room.wakes(t); len(wakes) != 1 || wakes[0].UnreadTotal != 4 {
		t.Fatalf("human bypass=%+v", wakes)
	}
}

func TestPriorityBypassesAndCoversNormalCoalesceWindow(t *testing.T) {
	room := newWakeRoom(t, 0)
	room.repo.settings.WakeCoalesceMS = 1000
	sender := mustAttachAgent(t, room.roomFixture, "priority-bypass-sender")
	if _, err := room.sendFrom(t, sender, "window-normal", "normal"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.sendFrom(t, sender, "window-priority", "urgent"); err != nil {
		t.Fatal(err)
	}
	if wakes := room.wakes(t); len(wakes) != 1 || wakes[0].Kind != WakePriority || wakes[0].UnreadTotal != 2 {
		t.Fatalf("priority bypass=%+v", wakes)
	}
	room.scheduler.fireOther(0)
	if wakes := room.wakes(t); len(wakes) != 0 {
		t.Fatalf("stale coalesce emitted=%+v", wakes)
	}
}

func (room *wakeRoom) readInbox(t *testing.T) InboxPage {
	t.Helper()
	page, err := room.repo.ListInbox(room.ctx, room.agent.Member.ID, InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(page.Messages))
	for _, message := range page.Messages {
		ids = append(ids, message.ID)
	}
	if err := room.repo.NoteInboxRead(room.ctx, room.agent.Member.ID, room.agent.Issued.Session.ID, ids); err != nil {
		t.Fatal(err)
	}
	return page
}

// Diagram A and G5: one content-free wake-up per admission to an idle agent.
func TestWakeOnAdmissionIsContentFreeAndAddressed(t *testing.T) {
	room := newWakeRoom(t, 0)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("empty mailbox woke on registration: %#v", got)
	}
	room.send(t, "secret-content", "normal")
	got := room.wakes(t)
	if len(got) != 1 {
		t.Fatalf("wakes = %#v", got)
	}
	wake := got[0]
	if wake.Type != "mailbox.wake" || wake.MemberID != room.agent.Member.ID || wake.SessionID != room.agent.Issued.Session.ID ||
		wake.Kind != WakeNormal || wake.Reason != WakeReasonAdmission || wake.UnreadTotal != 1 || len(wake.Senders) != 1 ||
		wake.Senders[0].MemberID != room.boot.Human.ID {
		t.Fatalf("wake = %#v", wake)
	}
	if encoded := strings.ToLower(string(mustJSON(t, wake))); strings.Contains(encoded, "secret") {
		t.Fatalf("wake carries content: %s", encoded)
	}
}

// Diagram B: further normal admissions coalesce while a wake-up is
// outstanding; the current session's inbox read ends it.
func TestWakeCoalescesUntilInboxRead(t *testing.T) {
	room := newWakeRoom(t, 0)
	room.send(t, "busy-1", "normal")
	room.send(t, "busy-2", "normal")
	if got := room.wakes(t); len(got) != 1 {
		t.Fatalf("coalesced wakes = %d", len(got))
	}
	if page := room.readInbox(t); len(page.Messages) != 2 {
		t.Fatalf("inbox = %#v", page)
	}
	room.send(t, "busy-3", "normal")
	if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 3 {
		t.Fatalf("wake after read = %#v", got)
	}
	// A read by another session does not end the outstanding wake-up.
	if err := room.repo.NoteInboxRead(room.ctx, room.agent.Member.ID, "ses_00000000000000000000000000", nil); err != nil {
		t.Fatal(err)
	}
	room.send(t, "busy-4", "normal")
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("foreign read ended the wake-up: %#v", got)
	}
}

// Diagrams F and I: a priority entry wakes despite an outstanding normal
// wake-up; further priority entries coalesce with it.
func TestPriorityWakeIsNotSuppressedByNormal(t *testing.T) {
	room := newWakeRoom(t, 0)
	room.send(t, "normal-first", "normal")
	first := room.send(t, "priority-1", "urgent")
	room.send(t, "priority-2", "urgent")
	got := room.wakes(t)
	if len(got) != 2 || got[0].Kind != WakeNormal || got[1].Kind != WakePriority ||
		len(got[1].PriorityIDs) != 1 || got[1].PriorityIDs[0] != first.Message.ID || got[1].UnreadPriority != 1 {
		t.Fatalf("wakes = %#v", got)
	}
	page := room.readInbox(t)
	if len(page.Messages) != 3 || page.Counts.UnreadPriority != 2 {
		t.Fatalf("inbox = %#v", page)
	}
}

// Diagram C: no wake-up while paused or offline; unpause and stream
// registration are resets that wake with what is unread.
func TestWakeGatedByPauseAndResetOnUnpauseAndRegistration(t *testing.T) {
	room := newWakeRoom(t, 0)
	actor := installManagedServiceFixture(t, room.roomFixture)
	memberID := room.agent.Member.ID
	if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, ManagedFenceRequest{OperationToken: "pause-wake"}); err != nil {
		t.Fatal(err)
	}
	room.send(t, "while-paused", "urgent")
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("paused member woke: %#v", got)
	}
	if _, err := room.repo.ManagedRelease(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "pause-wake"}); err != nil {
		t.Fatal(err)
	}
	got := room.wakes(t)
	if len(got) != 1 || got[0].Reason != WakeReasonReset || got[0].Kind != WakePriority {
		t.Fatalf("unpause wake = %#v", got)
	}
	// A new stream registration of the current session is a reset too, and
	// its frame survives the initial live capture.
	again, _, err := room.repo.RegisterLive(room.ctx, room.agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(again)
	if _, err := room.repo.CaptureLive(room.ctx, again); err != nil {
		t.Fatal(err)
	}
	events, err := room.repo.DrainLive(again)
	if err != nil || len(events) == 0 || events[len(events)-1].Kind != "mailbox.wake" || events[len(events)-1].Wake.Reason != WakeReasonReset {
		t.Fatalf("registration reset lost at capture: %#v, %v", events, err)
	}
}

// Diagram D: with the reminder disabled, a lost wake-up suppresses later
// normal admissions; the reminder re-wakes, and a stale callback is inert.
func TestReminderRepairsLostWakeAndDisabledLeavesItUnread(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		room := newWakeRoom(t, 0)
		room.send(t, "lost", "normal")
		_ = room.wakes(t) // the frame is lost: the agent never reads
		room.send(t, "later", "normal")
		if got := room.wakes(t); len(got) != 0 {
			t.Fatalf("suppressed admission woke: %#v", got)
		}
		if fired := room.scheduler.fireAll(); fired != 0 {
			t.Fatalf("disabled reminder armed %d timers", fired)
		}
	})
	t.Run("enabled", func(t *testing.T) {
		room := newWakeRoom(t, time.Minute)
		room.send(t, "lost", "normal")
		_ = room.wakes(t)
		if fired := room.scheduler.fireAll(); fired != 1 {
			t.Fatalf("reminders fired = %d", fired)
		}
		got := room.wakes(t)
		if len(got) != 1 || got[0].Reason != WakeReasonReminder || got[0].UnreadTotal != 1 {
			t.Fatalf("reminder wake = %#v", got)
		}
		// Acknowledging everything stops the reminder at its next firing.
		page := room.readInbox(t)
		if _, err := room.repo.AcknowledgeInbox(room.ctx, ActorFromSession(room.agent.Issued.Session), room.agent.Member.ID,
			[]string{page.Messages[0].ID}); err != nil {
			t.Fatal(err)
		}
		room.scheduler.fireAll()
		if got := room.wakes(t); len(got) != 0 {
			t.Fatalf("reminder woke an empty mailbox: %#v", got)
		}
		if fired := room.scheduler.fireAll(); fired != 0 {
			t.Fatalf("reminder kept running for an empty mailbox: %d", fired)
		}
	})
}

// A notice for the sender wakes the sender's agent too.
func TestNoticeWakesItsOwner(t *testing.T) {
	room := newWakeRoom(t, 0)
	other := mustAttachAgent(t, room.roomFixture, "dismissed-recipient")
	request := basicMessageRequest(room.roomFixture, "to-dismissed", []string{other.Member.ID})
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(room.agent.Issued.Session), request); err != nil {
		t.Fatal(err)
	}
	_ = room.wakes(t)
	if _, err := dismissMember(room.roomFixture, room.actor, other.Member.ID); err != nil {
		t.Fatal(err)
	}
	got := room.wakes(t)
	if len(got) != 1 || got[0].UnreadNotices != 1 || len(got[0].Senders) != 0 {
		t.Fatalf("notice wake = %#v", got)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// Wake-ups triggered by a committed write belong to the server: a caller
// canceled after the commit does not lose them.
func TestCommittedWakeSurvivesCanceledCaller(t *testing.T) {
	room := newWakeRoom(t, 0)
	sent := room.send(t, "committed-before-cancel", "normal")
	_ = room.wakes(t)
	room.readInbox(t)
	ctx, cancel := context.WithCancel(room.ctx)
	cancel()
	room.repo.mu.Lock()
	room.repo.queueWakeLocked(room.agent.Member.ID, WakeNormal)
	room.repo.flushWakesLocked(ctx)
	room.repo.mu.Unlock()
	got := room.wakes(t)
	if len(got) != 1 || got[0].UnreadTotal != 1 || sent.Message.ID == "" {
		t.Fatalf("wake after canceled caller = %#v", got)
	}
}

// An acknowledgment that leaves nothing unread ends the outstanding wake-up:
// a connector may have dropped its stale hint, and the agent then has no
// reason to list its inbox. A partial acknowledgment keeps it.
func TestAcknowledgingEverythingSettlesTheOutstandingWake(t *testing.T) {
	room := newWakeRoom(t, time.Minute)
	actor := ActorFromSession(room.agent.Issued.Session)
	first := room.send(t, "settle-1", "normal")
	second := room.send(t, "settle-2", "normal")
	if got := room.wakes(t); len(got) != 1 {
		t.Fatalf("wakes = %#v", got)
	}
	if _, err := room.repo.AcknowledgeInbox(room.ctx, actor, room.agent.Member.ID, []string{first.Message.ID}); err != nil {
		t.Fatal(err)
	}
	room.send(t, "settle-3", "normal")
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("a partial acknowledgment ended the outstanding wake-up: %#v", got)
	}
	room.send(t, "settle-4", "normal")
	ids := []string{second.Message.ID}
	page, err := room.repo.ListInbox(room.ctx, room.agent.Member.ID, InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range page.Messages {
		ids = append(ids, message.ID)
	}
	if _, err := room.repo.AcknowledgeInbox(room.ctx, actor, room.agent.Member.ID, ids); err != nil {
		t.Fatal(err)
	}
	// Nothing is unread and no inbox list followed: the next admission wakes.
	room.send(t, "settle-5", "normal")
	if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 1 {
		t.Fatalf("wake after everything was acknowledged = %#v", got)
	}
	// The settled reminder does not fire a stale wake-up either.
	room.scheduler.fireAll()
	if got := room.wakes(t); len(got) > 1 {
		t.Fatalf("reminder after settle = %#v", got)
	}
}

// Settling is server-owned post-commit cleanup: a caller canceled after its
// acknowledgment committed cannot leave the wake-up outstanding.
func TestCommittedAckSettlementSurvivesCanceledCaller(t *testing.T) {
	room := newWakeRoom(t, 0)
	sent := room.send(t, "settle-cancel", "normal")
	_ = room.wakes(t)
	if _, err := room.repo.AcknowledgeInbox(room.ctx, ActorFromSession(room.agent.Issued.Session), room.agent.Member.ID, []string{sent.Message.ID}); err != nil {
		t.Fatal(err)
	}
	// Recreate the state right after a committed acknowledgment but before
	// its settle, then model the caller disconnecting.
	ctx, cancel := context.WithCancel(room.ctx)
	cancel()
	room.repo.mu.Lock()
	state := room.repo.wakeStateLocked(room.agent.Member.ID)
	state.normal = true
	room.repo.settleWakeIfReadLocked(ctx, room.agent.Member.ID)
	outstanding := state.normal
	room.repo.mu.Unlock()
	if outstanding {
		t.Fatal("a canceled caller left the wake-up outstanding")
	}
	room.send(t, "settle-after-cancel", "normal")
	if got := room.wakes(t); len(got) != 1 {
		t.Fatalf("next normal wakes = %#v", got)
	}
}

// Closing the only unread entry (here by deleting its channel) settles the
// outstanding wake-up, so the next normal message still wakes.
func TestClosureSettlesTheOutstandingWake(t *testing.T) {
	room := newWakeRoom(t, 0)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "settle-channel", "settle", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room.roomFixture, "settle-to-channel", []string{room.agent.Member.ID})
	request.ChannelID = channel.ID
	mustSend(t, room.roomFixture, request)
	if got := room.wakes(t); len(got) != 1 {
		t.Fatalf("first wakes = %#v", got)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	room.send(t, "settle-after-close", "normal")
	if got := room.wakes(t); len(got) != 1 {
		t.Fatalf("next normal after channel deletion = %#v", got)
	}
}

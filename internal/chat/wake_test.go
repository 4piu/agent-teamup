package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

// batchScheduler is the room's fake timer service. It fires only the timers a
// test's clock has reached, in order, and can replay the callbacks of stopped
// timers to model callbacks already queued when their timer stopped.
type batchScheduler struct {
	mu     sync.Mutex
	clock  *testClock
	timers []*scheduledTimer
}

type scheduledTimer struct {
	scheduler *batchScheduler
	at        time.Time
	callback  func()
	stopped   bool
	fired     bool
}

func (timer *scheduledTimer) Stop() bool {
	timer.scheduler.mu.Lock()
	defer timer.scheduler.mu.Unlock()
	was := !timer.stopped && !timer.fired
	timer.stopped = true
	return was
}

func (scheduler *batchScheduler) AfterFunc(delay time.Duration, callback func()) LiveTimer {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	timer := &scheduledTimer{scheduler: scheduler, at: scheduler.clock.Now().Add(delay), callback: callback}
	scheduler.timers = append(scheduler.timers, timer)
	return timer
}

// active counts armed timers.
func (scheduler *batchScheduler) active() int {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	count := 0
	for _, timer := range scheduler.timers {
		if !timer.stopped && !timer.fired {
			count++
		}
	}
	return count
}

// nextIn is the wait until the single armed timer; it fails if there are not
// exactly one.
func (scheduler *batchScheduler) nextIn(t *testing.T) time.Duration {
	t.Helper()
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	var found []time.Duration
	for _, timer := range scheduler.timers {
		if !timer.stopped && !timer.fired {
			found = append(found, timer.at.Sub(scheduler.clock.Now()))
		}
	}
	if len(found) != 1 {
		t.Fatalf("armed timers = %v, want exactly one", found)
	}
	return found[0]
}

// advance moves the clock and fires every armed timer it reached.
func (scheduler *batchScheduler) advance(duration time.Duration) {
	scheduler.clock.Advance(duration)
	for {
		scheduler.mu.Lock()
		var due []*scheduledTimer
		for _, timer := range scheduler.timers {
			if !timer.stopped && !timer.fired && !timer.at.After(scheduler.clock.Now()) {
				due = append(due, timer)
			}
		}
		sort.SliceStable(due, func(i, j int) bool { return due[i].at.Before(due[j].at) })
		if len(due) == 0 {
			scheduler.mu.Unlock()
			return
		}
		due[0].fired = true
		callback := due[0].callback
		scheduler.mu.Unlock()
		callback()
	}
}

// fireStale runs the callback of every stopped timer.
func (scheduler *batchScheduler) fireStale() int {
	scheduler.mu.Lock()
	var callbacks []func()
	for _, timer := range scheduler.timers {
		if timer.stopped && !timer.fired {
			timer.fired = true
			callbacks = append(callbacks, timer.callback)
		}
	}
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
	scheduler *batchScheduler
	agent     AgentAttachment
	stream    LiveRegistration
}

// newWakeRoom is a room whose entries are due the moment they are admitted.
func newWakeRoom(t *testing.T) *wakeRoom {
	return newBatchRoom(t, func(selected *settings.Settings) {
		selected.NormalDelayMS, selected.AmendMS = 0, 0
	})
}

// newBatchRoom keeps the default delays unless configure changes them.
func newBatchRoom(t *testing.T, configure func(*settings.Settings)) *wakeRoom {
	t.Helper()
	selected := settings.Defaults()
	if configure != nil {
		configure(&selected)
	}
	scheduler := &batchScheduler{}
	room := newRoomFixtureWithSessions(t, Config{Settings: &selected, Live: LiveConfig{AfterFunc: scheduler.AfterFunc}},
		session.Config{LeaseDuration: 1000 * time.Hour})
	scheduler.clock = room.clock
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

// readInbox lists the inbox and reports exactly what it returned as presented.
func (room *wakeRoom) readInbox(t *testing.T) InboxPage {
	t.Helper()
	return room.readInboxFiltered(t, InboxFilter{})
}

func (room *wakeRoom) readInboxFiltered(t *testing.T, filter InboxFilter) InboxPage {
	t.Helper()
	page, err := room.repo.ListInbox(room.ctx, room.agent.Member.ID, filter)
	if err != nil {
		t.Fatal(err)
	}
	var messageIDs, noticeIDs []string
	for _, message := range page.Messages {
		messageIDs = append(messageIDs, message.ID)
	}
	for _, notice := range page.Notices {
		noticeIDs = append(noticeIDs, notice.ID)
	}
	if err := room.repo.NoteInboxRead(room.ctx, room.agent.Member.ID, room.agent.Issued.Session.ID, messageIDs, noticeIDs); err != nil {
		t.Fatal(err)
	}
	return page
}

// uncovered counts the agent's unread entries and notices no wake has covered.
func (room *wakeRoom) uncovered(t *testing.T) int {
	t.Helper()
	return queryCount(t, room.store.DB(), `SELECT
(SELECT count(*) FROM mailbox_entries WHERE state='unread' AND wake_covered_at_us IS NULL) +
(SELECT count(*) FROM mailbox_notices WHERE state='unread' AND wake_covered_at_us IS NULL)`)
}

func (room *wakeRoom) register(t *testing.T) LiveRegistration {
	t.Helper()
	stream, _, err := room.repo.RegisterLive(room.ctx, room.agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.repo.UnregisterLive(stream) })
	return stream
}

func drainWakes(t *testing.T, repo *Repository, stream LiveRegistration) []MailboxWake {
	t.Helper()
	events, err := repo.DrainLive(stream)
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

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestWakeOnAdmissionIsContentFreeAndAddressed(t *testing.T) {
	room := newWakeRoom(t)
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

func TestDrainedWakeKeepsEmptyHintArrays(t *testing.T) {
	room := newWakeRoom(t)
	room.send(t, "normal-array", "normal")
	got := room.wakes(t)
	if len(got) != 1 {
		t.Fatal(got)
	}
	var value map[string]any
	if err := json.Unmarshal(mustJSON(t, got[0]), &value); err != nil {
		t.Fatal(err)
	}
	if _, ok := value["priority_ids"].([]any); !ok {
		t.Fatalf("frame hint is not an array: %s", mustJSON(t, got[0]))
	}
}

// A single normal entry wakes at its delay; urgent wakes at once with the
// priority kind. Human and agent senders wait alike.
func TestNormalWaitsItsDelayAndUrgentWakesAtOnce(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "human-normal", "normal")
	sender := mustAttachAgent(t, room.roomFixture, "agent-sender")
	if _, err := room.sendFrom(t, sender, "agent-normal", "normal"); err != nil {
		t.Fatal(err)
	}
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("normal admission woke at once: %#v", got)
	}
	room.scheduler.advance(59 * time.Second)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("woke before the delay: %#v", got)
	}
	// The second entry postpones the first by one amendment (80s); the second
	// is itself due at 60s, so the batch wakes then.
	room.scheduler.advance(time.Second)
	got := room.wakes(t)
	if len(got) != 1 || got[0].Kind != WakeNormal || got[0].UnreadTotal != 2 {
		t.Fatalf("delay wake = %#v", got)
	}
	room.send(t, "urgent", "urgent")
	got = room.wakes(t)
	if len(got) != 1 || got[0].Kind != WakePriority || got[0].Reason != WakeReasonAdmission {
		t.Fatalf("urgent wake = %#v", got)
	}
	if room.uncovered(t) != 0 || room.scheduler.active() != 0 {
		t.Fatalf("uncovered=%d timers=%d", room.uncovered(t), room.scheduler.active())
	}
}

func TestBurstGivesOneWakeAtTheAmendedDueTime(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "burst-0", "normal")
	room.scheduler.advance(10 * time.Second)
	room.send(t, "burst-1", "normal")
	room.scheduler.advance(10 * time.Second)
	room.send(t, "burst-2", "normal")
	// Due times: 0+60+2*20, 10+60+20 and 20+60 seconds; the earliest is 80s.
	if in := room.scheduler.nextIn(t); in != 60*time.Second {
		t.Fatalf("timer waits %v, want 60s", in)
	}
	room.scheduler.advance(59 * time.Second)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("early burst wake: %#v", got)
	}
	room.scheduler.advance(time.Second)
	if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 3 {
		t.Fatalf("burst wakes = %#v", got)
	}
	room.scheduler.advance(10 * time.Hour)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("extra wakes after the batch: %#v", got)
	}
}

func TestAmendmentsStopAtMaxAmendments(t *testing.T) {
	room := newBatchRoom(t, func(selected *settings.Settings) { selected.LowDelayMS = -1 })
	sender := mustAttachAgent(t, room.roomFixture, "low-sender")
	room.send(t, "first-normal", "normal")
	for index := 0; index < 5; index++ {
		room.scheduler.advance(time.Second)
		if _, err := room.sendFrom(t, sender, "low-"+string(rune('a'+index)), "low"); err != nil {
			t.Fatal(err)
		}
	}
	// Five later items would add 100s; the cap of three allows 60s: due 120s.
	if in := room.scheduler.nextIn(t); in != 115*time.Second {
		t.Fatalf("timer waits %v, want 115s", in)
	}
	room.scheduler.advance(114 * time.Second)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("woke before the capped due time: %#v", got)
	}
	room.scheduler.advance(time.Second)
	if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 6 {
		t.Fatalf("capped wake = %#v", got)
	}
}

func TestLowNeverHasNoTimerAndRidesTheNextWake(t *testing.T) {
	room := newBatchRoom(t, func(selected *settings.Settings) { selected.LowDelayMS = -1 })
	room.send(t, "low-never", "low")
	if room.scheduler.active() != 0 {
		t.Fatal("a low entry with no delay armed a timer")
	}
	room.scheduler.advance(48 * time.Hour)
	if got := room.wakes(t); len(got) != 0 || room.uncovered(t) != 1 {
		t.Fatalf("low woke on its own: %#v uncovered=%d", got, room.uncovered(t))
	}
	room.send(t, "normal-after-low", "normal")
	room.scheduler.advance(time.Minute)
	got := room.wakes(t)
	if len(got) != 1 || got[0].UnreadTotal != 2 || room.uncovered(t) != 0 {
		t.Fatalf("ride-along wake = %#v uncovered=%d", got, room.uncovered(t))
	}
}

func TestLowDelayWakesAtItsDelay(t *testing.T) {
	room := newBatchRoom(t, func(selected *settings.Settings) { selected.LowDelayMS = 300000 })
	room.send(t, "low-timed", "low")
	room.scheduler.advance(299 * time.Second)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("early low wake: %#v", got)
	}
	room.scheduler.advance(time.Second)
	if got := room.wakes(t); len(got) != 1 || got[0].Kind != WakeNormal {
		t.Fatalf("low wake = %#v", got)
	}
}

// Later means a higher project sequence, never a later timestamp.
func TestLaterEntriesAreCountedBySequenceNotTimestamp(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "first-sequence", "normal")
	room.send(t, "second-sequence", "normal")
	// The second message carries the earlier timestamp.
	mustWakeExec(t, room.store.DB(), `UPDATE messages SET created_at_us = created_at_us + 10000000
WHERE accepted_sequence = (SELECT min(accepted_sequence) FROM messages)`)
	room.repo.mu.Lock()
	room.repo.evaluateBatchLocked(room.ctx, room.agent.Member.ID, WakeReasonAdmission)
	room.repo.mu.Unlock()
	// By sequence: first = 10+60+20 = 90s, second = 0+60 = 60s. By timestamp the
	// first would be the later entry and the batch would be due at 70s.
	if in := room.scheduler.nextIn(t); in != 60*time.Second {
		t.Fatalf("timer waits %v, want 60s", in)
	}
}

func TestReadCoversTheWholeBatchAndClearsTheTimer(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "read-1", "normal")
	room.send(t, "read-2", "normal")
	if page := room.readInbox(t); len(page.Messages) != 2 {
		t.Fatalf("inbox = %#v", page)
	}
	if room.scheduler.active() != 0 || room.uncovered(t) != 0 {
		t.Fatalf("timers=%d uncovered=%d", room.scheduler.active(), room.uncovered(t))
	}
	room.scheduler.advance(time.Hour)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("wake after a full read: %#v", got)
	}
	// Covered entries stay unread; a new entry starts a new batch of one.
	room.send(t, "read-3", "normal")
	room.scheduler.advance(time.Minute)
	if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 3 {
		t.Fatalf("new batch wake = %#v", got)
	}
}

func TestPagedReadCoversOnlyWhatItPresented(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "page-1", "normal")
	room.send(t, "page-2", "normal")
	room.send(t, "page-3", "normal")
	page := room.readInboxFiltered(t, InboxFilter{Limit: 1})
	if len(page.Messages) != 1 || !page.HasMore {
		t.Fatalf("page = %#v", page)
	}
	if room.uncovered(t) != 2 || room.scheduler.active() != 1 {
		t.Fatalf("uncovered=%d timers=%d", room.uncovered(t), room.scheduler.active())
	}
	// A read by another session covers nothing.
	if err := room.repo.NoteInboxRead(room.ctx, room.agent.Member.ID, "ses_00000000000000000000000000", []string{"msg_x"}, nil); err != nil {
		t.Fatal(err)
	}
	if room.uncovered(t) != 2 {
		t.Fatalf("foreign read covered entries: %d uncovered", room.uncovered(t))
	}
	room.scheduler.advance(time.Minute)
	if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 3 || room.uncovered(t) != 0 {
		t.Fatalf("hidden entries did not wake: %#v", got)
	}
}

func TestChannelFilteredReadLeavesOtherChannelsDriving(t *testing.T) {
	room := newBatchRoom(t, nil)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "filtered", "filtered", "")
	if err != nil {
		t.Fatal(err)
	}
	room.send(t, "global-entry", "normal")
	request := basicMessageRequest(room.roomFixture, "channel-entry", []string{room.agent.Member.ID})
	request.ChannelID = channel.ID
	mustSend(t, room.roomFixture, request)
	page := room.readInboxFiltered(t, InboxFilter{ChannelID: channel.ID})
	if len(page.Messages) != 1 || room.uncovered(t) != 1 {
		t.Fatalf("page=%d uncovered=%d", len(page.Messages), room.uncovered(t))
	}
	room.scheduler.advance(time.Minute)
	if got := room.wakes(t); len(got) != 1 {
		t.Fatalf("hidden entry did not wake: %#v", got)
	}
}

func TestNoPeriodicReminderAndOneTimerPerRecipient(t *testing.T) {
	room := newBatchRoom(t, nil)
	for index := 0; index < 4; index++ {
		room.send(t, "timer-"+string(rune('a'+index)), "normal")
		if room.scheduler.active() != 1 {
			t.Fatalf("timers after send %d = %d", index, room.scheduler.active())
		}
	}
	room.scheduler.advance(2 * time.Minute)
	if got := room.wakes(t); len(got) != 1 {
		t.Fatalf("wakes = %#v", got)
	}
	if room.scheduler.active() != 0 {
		t.Fatalf("a timer is armed with nothing pending: %d", room.scheduler.active())
	}
	room.scheduler.advance(24 * time.Hour)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("reminder wake: %#v", got)
	}
}

// An admission arriving as the timer is due is serialized with it: the
// admission acts on the batch first, and the superseded callback is inert.
func TestAdmissionRacingTheTimerIsSerializedAndStaleCallbackIsInert(t *testing.T) {
	t.Run("normal admission postpones the earlier entry", func(t *testing.T) {
		room := newBatchRoom(t, nil)
		room.send(t, "race-1", "normal")
		room.clock.Advance(time.Minute) // due, timer not yet run
		room.send(t, "race-2", "normal")
		if got := room.wakes(t); len(got) != 0 || room.uncovered(t) != 2 {
			t.Fatalf("admission at the due time woke: %#v uncovered=%d", got, room.uncovered(t))
		}
		if fired := room.scheduler.fireStale(); fired == 0 {
			t.Fatal("the superseded callback was not replayed")
		}
		if got := room.wakes(t); len(got) != 0 {
			t.Fatalf("stale callback woke: %#v", got)
		}
		room.scheduler.advance(20 * time.Second)
		if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 2 || room.uncovered(t) != 0 {
			t.Fatalf("batch wake = %#v", got)
		}
	})
	t.Run("urgent admission wakes once for both entries", func(t *testing.T) {
		room := newBatchRoom(t, nil)
		room.send(t, "race-normal", "normal")
		room.clock.Advance(time.Minute)
		room.send(t, "race-urgent", "urgent")
		got := room.wakes(t)
		if len(got) != 1 || got[0].UnreadTotal != 2 || got[0].Kind != WakePriority || room.uncovered(t) != 0 {
			t.Fatalf("urgent at the due time = %#v uncovered=%d", got, room.uncovered(t))
		}
		room.scheduler.fireStale()
		if got := room.wakes(t); len(got) != 0 {
			t.Fatalf("stale callback woke again: %#v", got)
		}
	})
}

func TestTimerFiringBeforeAdmissionGivesTwoOrderedWakes(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "ordered-1", "normal")
	room.scheduler.advance(time.Minute)
	first := room.wakes(t)
	room.send(t, "ordered-2", "normal")
	room.scheduler.advance(time.Minute)
	second := room.wakes(t)
	if len(first) != 1 || first[0].UnreadTotal != 1 || len(second) != 1 || second[0].UnreadTotal != 2 || room.uncovered(t) != 0 {
		t.Fatalf("first=%#v second=%#v", first, second)
	}
}

func TestCoverageIsCommittedBeforeTheEnqueue(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "cover-first", "normal")
	mustWakeExec(t, room.store.DB(), `CREATE TRIGGER fail_cover BEFORE UPDATE OF wake_covered_at_us ON mailbox_entries BEGIN SELECT RAISE(ABORT, 'cover failed'); END`)
	room.scheduler.advance(time.Minute)
	if got := room.wakes(t); len(got) != 0 || room.uncovered(t) != 1 {
		t.Fatalf("a wake was enqueued without durable coverage: %#v uncovered=%d", got, room.uncovered(t))
	}
	mustWakeExec(t, room.store.DB(), `DROP TRIGGER fail_cover`)
	room.repo.mu.Lock()
	room.repo.resetWakeLocked(room.ctx, room.agent.Member.ID, WakeReasonReset)
	room.repo.mu.Unlock()
	if got := room.wakes(t); len(got) != 1 || got[0].Reason != WakeReasonReset || room.uncovered(t) != 0 {
		t.Fatalf("retry after a failed commit = %#v", got)
	}
}

// A crash between the coverage commit and the enqueue leaves the mail covered
// and unannounced; a reset does not repair it, a later batch does.
func TestResetDoesNotRepairCoveredMailButALaterBatchSurfacesIt(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "covered-before-crash", "normal")
	mustWakeExec(t, room.store.DB(), `UPDATE mailbox_entries SET wake_covered_at_us = 1`)
	room.scheduler.advance(time.Hour)
	again := room.register(t)
	if got := drainWakes(t, room.repo, again); len(got) != 0 {
		t.Fatalf("registration repaired covered mail: %#v", got)
	}
	room.send(t, "later-batch", "normal")
	room.scheduler.advance(time.Minute)
	if got := drainWakes(t, room.repo, again); len(got) != 1 || got[0].UnreadTotal != 2 {
		t.Fatalf("later batch wake = %#v", got)
	}
}

func TestOverflowDoesNotClaimCoverage(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.repo.live.mu.Lock()
	room.repo.live.config.MaxBufferEvents = 1
	room.repo.live.mu.Unlock()
	room.send(t, "overflow-1", "urgent")
	room.send(t, "overflow-2", "normal")
	room.scheduler.advance(time.Minute)
	if got := room.uncovered(t); got != 1 {
		t.Fatalf("uncovered after an overflowed stream = %d, want 1", got)
	}
}

func TestRestartRecomputesFromDurableRows(t *testing.T) {
	for _, test := range []struct {
		name      string
		elapsed   time.Duration
		wantWake  bool
		wantTimer time.Duration
	}{
		{name: "overdue", elapsed: 90 * time.Second, wantWake: true},
		{name: "future", elapsed: 20 * time.Second, wantTimer: 40 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			room := newBatchRoom(t, nil)
			room.send(t, "before-restart", "normal")
			room.clock.Advance(test.elapsed)
			selected := room.repo.settings.Get()
			scheduler := &batchScheduler{clock: room.clock}
			restarted, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock, Settings: &selected, Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
			if err != nil {
				t.Fatal(err)
			}
			replacement, err := restarted.ReattachAgentSession(room.ctx, testAgentRequest("wake-agent"))
			if err != nil {
				t.Fatal(err)
			}
			if scheduler.active() != 0 {
				t.Fatal("a restarted server armed a timer for an offline recipient")
			}
			stream, _, err := restarted.RegisterLive(room.ctx, replacement.Issued.Handle)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.UnregisterLive(stream)
			wakes := drainWakes(t, restarted, stream)
			if test.wantWake {
				if len(wakes) != 1 || wakes[0].Reason != WakeReasonReset || scheduler.active() != 0 {
					t.Fatalf("overdue restart = %#v timers=%d", wakes, scheduler.active())
				}
				return
			}
			if len(wakes) != 0 || scheduler.nextIn(t) != test.wantTimer {
				t.Fatalf("future restart = %#v timers=%d", wakes, scheduler.active())
			}
			scheduler.advance(test.wantTimer)
			if wakes := drainWakes(t, restarted, stream); len(wakes) != 1 {
				t.Fatalf("armed timer woke %#v", wakes)
			}
		})
	}
}

// Overdue while offline or paused stops the timer and keeps the durable
// state; registration or unpause evaluates once.
func TestOverdueWhileOfflineOrPausedWaitsForARegistrationOrUnpause(t *testing.T) {
	t.Run("offline", func(t *testing.T) {
		room := newBatchRoom(t, nil)
		room.send(t, "armed-then-offline", "normal")
		room.repo.UnregisterLive(room.stream)
		room.scheduler.advance(10 * time.Minute)
		if room.scheduler.active() != 0 || room.uncovered(t) != 1 {
			t.Fatalf("timers=%d uncovered=%d", room.scheduler.active(), room.uncovered(t))
		}
		room.send(t, "while-offline", "normal")
		if room.scheduler.active() != 0 {
			t.Fatal("an offline recipient got a past-due timer")
		}
		stream := room.register(t)
		if got := drainWakes(t, room.repo, stream); len(got) != 1 || got[0].Reason != WakeReasonReset || got[0].UnreadTotal != 2 {
			t.Fatalf("registration wake = %#v", got)
		}
		again := room.register(t)
		if got := drainWakes(t, room.repo, again); len(got) != 0 {
			t.Fatalf("second registration woke again: %#v", got)
		}
	})
	t.Run("paused", func(t *testing.T) {
		room := newBatchRoom(t, func(selected *settings.Settings) { selected.NormalDelayMS = 20000 })
		actor := installManagedServiceFixture(t, room.roomFixture)
		memberID := room.agent.Member.ID
		if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, ManagedFenceRequest{OperationToken: "pause-batch"}); err != nil {
			t.Fatal(err)
		}
		room.send(t, "while-paused", "normal")
		room.send(t, "while-paused-urgent", "urgent")
		room.scheduler.advance(30 * time.Second)
		if got := room.wakes(t); len(got) != 0 || room.scheduler.active() != 0 {
			t.Fatalf("paused member: wakes=%#v timers=%d", got, room.scheduler.active())
		}
		if _, err := room.repo.ManagedRelease(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "pause-batch"}); err != nil {
			t.Fatal(err)
		}
		got := room.wakes(t)
		if len(got) != 1 || got[0].Reason != WakeReasonReset || got[0].Kind != WakePriority || got[0].UnreadTotal != 2 {
			t.Fatalf("unpause wake = %#v", got)
		}
	})
	t.Run("not yet due while paused", func(t *testing.T) {
		room := newBatchRoom(t, nil)
		actor := installManagedServiceFixture(t, room.roomFixture)
		memberID := room.agent.Member.ID
		if _, err := room.repo.ManagedFence(room.ctx, actor, memberID, ManagedFenceRequest{OperationToken: "pause-future"}); err != nil {
			t.Fatal(err)
		}
		room.send(t, "paused-future", "normal")
		if _, err := room.repo.ManagedRelease(room.ctx, actor, memberID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "pause-future"}); err != nil {
			t.Fatal(err)
		}
		if got := room.wakes(t); len(got) != 0 || room.scheduler.nextIn(t) != time.Minute {
			t.Fatalf("early unpause woke or did not arm: %#v", got)
		}
	})
}

func TestStaleCallbacksAreInertAfterRearmAndShutdown(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.send(t, "stale-1", "normal")
	room.scheduler.advance(10 * time.Second)
	room.send(t, "stale-2", "normal") // re-arms: the first timer is stale
	room.clock.Advance(50 * time.Second)
	if fired := room.scheduler.fireStale(); fired != 1 {
		t.Fatalf("stale timers replayed = %d", fired)
	}
	if got := room.wakes(t); len(got) != 0 || room.uncovered(t) != 2 {
		t.Fatalf("a stale callback woke: %#v", got)
	}
	if err := room.repo.ShutdownSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	if room.scheduler.active() != 0 {
		t.Fatal("shutdown left a timer armed")
	}
	room.scheduler.advance(time.Hour)
	if fired := room.scheduler.fireStale(); fired == 0 {
		t.Fatal("the shutdown timer was not replayed")
	}
	// Shutdown ended the live stream; nothing covered the batch either.
	if room.uncovered(t) != 2 {
		t.Fatalf("a callback covered the batch after shutdown: %d uncovered", room.uncovered(t))
	}
}

// Notices are batch items with the normal base, ordered with messages by
// project sequence; the kind is priority only with urgent mail.
func TestNoticesJoinTheBatchAsNormalItems(t *testing.T) {
	room := newBatchRoom(t, nil)
	other := mustAttachAgent(t, room.roomFixture, "dismissed-recipient")
	request := basicMessageRequest(room.roomFixture, "to-dismissed", []string{other.Member.ID})
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(room.agent.Issued.Session), request); err != nil {
		t.Fatal(err)
	}
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("sending woke the sender: %#v", got)
	}
	room.send(t, "message-before-notice", "normal")
	room.scheduler.advance(10 * time.Second)
	if _, err := dismissMember(room.roomFixture, room.actor, other.Member.ID); err != nil {
		t.Fatal(err)
	}
	// The message is amended once by the later notice: 0+60+20 = 80s. The
	// notice has the normal base: 10+60 = 70s.
	if in := room.scheduler.nextIn(t); in != 60*time.Second {
		t.Fatalf("timer waits %v, want 60s", in)
	}
	room.scheduler.advance(59 * time.Second)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("woke before the notice's delay: %#v", got)
	}
	room.scheduler.advance(time.Second)
	got := room.wakes(t)
	if len(got) != 1 || got[0].Kind != WakeNormal || got[0].UnreadNotices != 1 || got[0].UnreadTotal != 2 || room.uncovered(t) != 0 {
		t.Fatalf("notice wake = %#v uncovered=%d", got, room.uncovered(t))
	}
}

func TestNoticeAloneWakesOnlyAfterTheNormalDelayAndNeverAsPriority(t *testing.T) {
	room := newBatchRoom(t, nil)
	other := mustAttachAgent(t, room.roomFixture, "dismissed-alone")
	request := basicMessageRequest(room.roomFixture, "to-dismissed-alone", []string{other.Member.ID})
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(room.agent.Issued.Session), request); err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room.roomFixture, room.actor, other.Member.ID); err != nil {
		t.Fatal(err)
	}
	if got := room.wakes(t); len(got) != 0 || room.scheduler.nextIn(t) != time.Minute {
		t.Fatalf("notice woke at once: %#v", got)
	}
	room.scheduler.advance(time.Minute)
	if got := room.wakes(t); len(got) != 1 || got[0].Kind != WakeNormal || got[0].UnreadNotices != 1 {
		t.Fatalf("notice wake = %#v", got)
	}
}

func TestNoticeReadCoversTheNotice(t *testing.T) {
	room := newBatchRoom(t, nil)
	other := mustAttachAgent(t, room.roomFixture, "dismissed-read")
	request := basicMessageRequest(room.roomFixture, "to-dismissed-read", []string{other.Member.ID})
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(room.agent.Issued.Session), request); err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room.roomFixture, room.actor, other.Member.ID); err != nil {
		t.Fatal(err)
	}
	if page := room.readInbox(t); len(page.Notices) != 1 {
		t.Fatalf("inbox = %#v", page)
	}
	if room.uncovered(t) != 0 || room.scheduler.active() != 0 {
		t.Fatalf("uncovered=%d timers=%d", room.uncovered(t), room.scheduler.active())
	}
}

// Every removal recomputes the batch and the single timer.
func TestPartialAcknowledgmentRecomputesTheTimer(t *testing.T) {
	room := newBatchRoom(t, func(selected *settings.Settings) { selected.LowDelayMS = -1 })
	sender := mustAttachAgent(t, room.roomFixture, "low-sender")
	room.send(t, "normal-head", "normal")
	var lows []string
	for _, key := range []string{"low-1", "low-2"} {
		result, err := room.sendFrom(t, sender, key, "low")
		if err != nil {
			t.Fatal(err)
		}
		lows = append(lows, result.Message.ID)
	}
	// Two later items amend the head to 100s.
	if in := room.scheduler.nextIn(t); in != 100*time.Second {
		t.Fatalf("timer waits %v, want 100s", in)
	}
	actor := ActorFromSession(room.agent.Issued.Session)
	if _, err := room.repo.AcknowledgeInbox(room.ctx, actor, room.agent.Member.ID, lows); err != nil {
		t.Fatal(err)
	}
	if in := room.scheduler.nextIn(t); in != time.Minute {
		t.Fatalf("timer waits %v after the acknowledgment, want 60s", in)
	}
}

func TestAcknowledgingEverythingClearsTheTimerAndNoEmptyWakeFollows(t *testing.T) {
	room := newBatchRoom(t, func(selected *settings.Settings) { selected.LowDelayMS = 300000 })
	sender := mustAttachAgent(t, room.roomFixture, "low-sender")
	first := room.send(t, "to-ack", "normal")
	actor := ActorFromSession(room.agent.Issued.Session)
	if _, err := room.repo.AcknowledgeInbox(room.ctx, actor, room.agent.Member.ID, []string{first.Message.ID}); err != nil {
		t.Fatal(err)
	}
	if room.scheduler.active() != 0 {
		t.Fatal("an empty batch kept a timer")
	}
	if fired := room.scheduler.fireStale(); fired == 0 {
		t.Fatal("the cleared timer was not replayed")
	}
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("empty wake: %#v", got)
	}
	// A low arriving afterwards is not woken early by the older shorter timer.
	room.scheduler.advance(30 * time.Second)
	if _, err := room.sendFrom(t, sender, "low-after", "low"); err != nil {
		t.Fatal(err)
	}
	room.scheduler.advance(31 * time.Second)
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("early low wake: %#v", got)
	}
	room.scheduler.advance(269 * time.Second)
	if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 1 {
		t.Fatalf("low wake = %#v", got)
	}
}

func TestChannelDeletionRecomputesTheBatch(t *testing.T) {
	room := newBatchRoom(t, nil)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "settle-channel", "settle", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room.roomFixture, "settle-to-channel", []string{room.agent.Member.ID})
	request.ChannelID = channel.ID
	mustSend(t, room.roomFixture, request)
	if room.scheduler.active() != 1 {
		t.Fatalf("timers = %d", room.scheduler.active())
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	if room.scheduler.active() != 0 {
		t.Fatal("channel deletion left a timer for an empty batch")
	}
	room.scheduler.advance(time.Hour)
	room.scheduler.fireStale()
	if got := room.wakes(t); len(got) != 0 {
		t.Fatalf("empty wake after channel deletion: %#v", got)
	}
}

// A wake whose write committed belongs to the server: a caller canceled after
// the commit does not lose it.
func TestCommittedAdmissionSurvivesCanceledCaller(t *testing.T) {
	room := newWakeRoom(t)
	room.send(t, "committed-before-cancel", "normal")
	_ = room.wakes(t)
	room.send(t, "second", "normal")
	_ = room.wakes(t)
	mustWakeExec(t, room.store.DB(), `UPDATE mailbox_entries SET wake_covered_at_us = NULL`)
	ctx, cancel := context.WithCancel(room.ctx)
	cancel()
	room.repo.mu.Lock()
	room.repo.queueBatchLocked(room.agent.Member.ID)
	room.repo.flushWakesLocked(ctx)
	room.repo.mu.Unlock()
	if got := room.wakes(t); len(got) != 1 || got[0].UnreadTotal != 2 {
		t.Fatalf("wake after canceled caller = %#v", got)
	}
}

// Urgent mail is never postponed by the entries that follow it, even when it
// was admitted while its recipient was offline.
func TestUrgentIsNotAmendedByLaterEntries(t *testing.T) {
	room := newBatchRoom(t, nil)
	room.repo.UnregisterLive(room.stream)
	room.send(t, "offline-urgent", "urgent")
	room.scheduler.advance(5 * time.Second)
	room.send(t, "offline-normal", "normal")
	stream := room.register(t)
	got := drainWakes(t, room.repo, stream)
	if len(got) != 1 || got[0].Kind != WakePriority || got[0].UnreadTotal != 2 || room.uncovered(t) != 0 {
		t.Fatalf("registration wake = %#v uncovered=%d", got, room.uncovered(t))
	}
}

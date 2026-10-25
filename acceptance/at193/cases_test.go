//go:build acceptance

package at193

// Case list (plain English, from the use case, before any code):
//
// Use case: someone sends a request to a member and gives it a reply deadline.
// By the deadline the recipient replies. If it doesn't, the recipient is
// reminded once; if it still doesn't reply after the grace period the sender is
// told once, and why. If the recipient can't be reminded (offline or paused),
// the sender is told at once and the reminder waits for the recipient. A server
// restart never loses a due step and never repeats one.
//
//  1. An idle online recipient that ends its turn without replying is woken once
//     by one reminder at the deadline; its sender hears nothing; it replies in
//     the grace period; the reminder is retired and the sender never hears
//     anything, however often anyone reads (C4, C5, C8, C11).
//  2. A recipient that is reminded and still doesn't reply gives its sender
//     exactly one notice, no earlier than the end of the grace period, that says
//     what state the recipient was in; the sender is woken once; reading again
//     and again creates nothing more (C5, C8).
//  3. A recipient that is offline at the deadline: the sender hears at once, not
//     after the grace period, and exactly once; the reminder waits unread and
//     wakes the recipient when it reconnects (C6, C11).
//  4. A recipient that is paused at the deadline: the sender hears at once, once;
//     the paused recipient is not woken; when it is unpaused it is woken once for
//     the waiting reminder (C6, C11).
//  5. The server is stopped across the deadline and started after it: the
//     reminder appears once, shortly after the start; the sender's notice
//     follows once; a further restart repeats nothing (C9, C8).
//  6. The server is stopped across the end of the grace period: the sender's
//     notice appears once, shortly after the start, and nothing is repeated
//     (C9, C8).
//  7. Replies sent at the very moment of the deadline, early or late by a few
//     milliseconds: whichever wins, the sender never gets a notice, the recipient
//     never has more than one reminder, and a reminder that exists is retired by
//     the reply (C8).
//  8. A person is not held to a deadline (A3, AS-7): an agent sends one request
//     with a deadline to the room's owner and to an idle worker, and neither
//     replies. The message shows the deadline to both; only the worker is
//     reminded, and the sender is told about the worker only. The owner gets no
//     reminder, no sender notice, no reply state and nothing else.

import (
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	senderID    = "19300001-0000-4000-8000-000000000001"
	recipientID = "19300002-0000-4000-8000-000000000002"
	// dueBound is the contract's bound on a due step while the server runs, or
	// after it starts serving (C-4, C-5, C-9).
	dueBound = 60 * time.Second
	// atOnce is the tester's reading of "at reply_by" for a step that has no
	// grace wait (C-6): the sender's notice must come with the reminder, not
	// after the grace period.
	atOnce = 10 * time.Second
)

// pair is a sender and a recipient, both real connected conversations that are
// idle, in a room whose grace period is graceMS.
func pair(t *testing.T, graceMS int) (*room, *host, *host) {
	t.Helper()
	r := newRoom(t, graceMS)
	sender := r.join(senderID)
	recipient := r.join(recipientID)
	return r, sender, recipient
}

func within(t *testing.T, what string, got time.Time, low, high time.Time) {
	t.Helper()
	if got.Before(low) || got.After(high) {
		t.Fatalf("%s created at %s, expected between %s and %s", what, got.Format(time.RFC3339Nano), low.Format(time.RFC3339Nano), high.Format(time.RFC3339Nano))
	}
}

// exactly asserts how many notices of a kind exist, now.
func exactly(t *testing.T, r *room, count int, kind, message, recipient string) []notice {
	t.Helper()
	got := r.noticesOf(kind, message, recipient)
	if len(got) != count {
		t.Fatalf("%d %s notice(s) for %s, expected %d: %v (all notices: %+v)", len(got), kind, message, count, ids(got), r.notices())
	}
	return got
}

func sleepUntil(t time.Time) { time.Sleep(time.Until(t)) }

// 1. The reminder wakes an idle recipient once; a reply in the grace period
// retires it and the sender is never told.
func TestIdleRecipientIsRemindedOnceAndReplyEndsIt(t *testing.T) {
	r, sender, recipient := pair(t, 12000)
	sent := time.Now()
	id := sender.send([]string{recipient.member}, "AT-193 case 1: please reply", map[string]any{"reply_within_ms": 4000})
	r.requireGrace()
	replyBy := r.replyBy(id)
	within(t, "stored reply_by", replyBy, sent.Add(3*time.Second), time.Now().Add(4*time.Second+500*time.Millisecond))
	recipient.wake(10*time.Second, "the request itself")
	recipient.turn() // reads the request, ends the turn without replying
	sleepUntil(replyBy.Add(-1500 * time.Millisecond))
	exactly(t, r, 0, "reply_requested", id, recipient.member) // nothing before the deadline
	waitFor(t, 4*time.Second+dueBound, "the reminder", func() bool { return len(r.noticesOf("reply_requested", id, recipient.member)) > 0 })
	reminder := exactly(t, r, 1, "reply_requested", id, recipient.member)[0]
	within(t, "reminder", reminder.Created, replyBy.Add(-time.Second), replyBy.Add(dueBound))
	if reminder.Owner != recipient.member || reminder.Body["sender_member_id"] != sender.member {
		t.Fatalf("reminder belongs to %s about sender %v", reminder.Owner, reminder.Body["sender_member_id"])
	}
	recipient.wake(15*time.Second, "the reminder")
	if extra := recipient.wakesWithin(3 * time.Second); len(extra) != 0 {
		t.Fatalf("the reminder woke the recipient %d more times: %v", len(extra), extra)
	}
	if !strings.Contains(recipient.inbox(), "asked for a reply by") {
		t.Fatal("the recipient's inbox does not show the reminder")
	}
	exactly(t, r, 0, "reply_overdue", id, recipient.member) // the grace period is running
	if state := r.show(id).replyState(t, recipient.member); state != "reminded" {
		t.Fatalf("reply_state %q after the reminder, expected reminded", state)
	}
	recipient.reply(sender.member, id, "AT-193 case 1: done")
	if state := r.show(id).replyState(t, recipient.member); state != "replied" {
		t.Fatalf("reply_state %q after the reply, expected replied", state)
	}
	if got := exactly(t, r, 1, "reply_requested", id, recipient.member)[0]; got.State != "acknowledged" {
		t.Fatalf("the reply left the reminder %s, expected acknowledged", got.State)
	}
	sleepUntil(replyBy.Add(12*time.Second + 5*time.Second)) // past the end of the grace period
	for range 3 {
		sender.inbox()
		recipient.inbox()
	}
	exactly(t, r, 0, "reply_overdue", id, recipient.member)
	exactly(t, r, 1, "reply_requested", id, recipient.member)
}

// 2. No reply after the reminder: one sender notice, after the grace period.
func TestNoReplyGivesTheSenderExactlyOneNoticeAfterGrace(t *testing.T) {
	r, sender, recipient := pair(t, 8000)
	id := sender.send([]string{recipient.member}, "AT-193 case 2: please reply", map[string]any{"reply_within_ms": 3000})
	r.requireGrace()
	replyBy := r.replyBy(id)
	recipient.wake(10*time.Second, "the request itself")
	recipient.turn()
	waitFor(t, 3*time.Second+dueBound, "the reminder", func() bool { return len(r.noticesOf("reply_requested", id, recipient.member)) > 0 })
	recipient.wake(15*time.Second, "the reminder")
	recipient.turn() // reads the reminder too, still no reply
	exactly(t, r, 0, "reply_overdue", id, recipient.member)
	sender.drain()
	graceEnd := replyBy.Add(8 * time.Second)
	waitFor(t, time.Until(graceEnd)+dueBound, "the sender's notice", func() bool { return len(r.noticesOf("reply_overdue", id, recipient.member)) > 0 })
	overdue := exactly(t, r, 1, "reply_overdue", id, recipient.member)[0]
	within(t, "sender notice", overdue.Created, graceEnd.Add(-time.Second), graceEnd.Add(dueBound))
	b := overdue.Body
	if overdue.Owner != sender.member || b["recipient_member_id"] != recipient.member || b["message_id"] != id {
		t.Fatalf("sender notice has the wrong owner or subject: %+v", overdue)
	}
	if b["reminded"] != true || b["read_state"] != "read" || b["presence"] != "online" || b["paused"] != false || b["activity_status"] != "idle" {
		t.Fatalf("sender notice does not state the recipient's state (reminded, read, online, not paused, idle): %v", b)
	}
	sender.wake(15*time.Second, "the sender's notice")
	text := sender.inbox()
	if !strings.Contains(text, "No reply from") || !strings.Contains(text, "They read it and stopped without replying") {
		t.Fatalf("the sender's inbox does not state why:\n%s", text)
	}
	if state := r.show(id).replyState(t, recipient.member); state != "notified" {
		t.Fatalf("reply_state %q after the sender's notice, expected notified", state)
	}
	time.Sleep(3 * time.Second)
	for range 3 {
		sender.inbox()
		recipient.inbox()
	}
	exactly(t, r, 1, "reply_overdue", id, recipient.member)
	exactly(t, r, 1, "reply_requested", id, recipient.member)
	if extra := sender.wakesWithin(2 * time.Second); len(extra) != 0 {
		t.Fatalf("the sender was woken %d more times", len(extra))
	}
}

// 3. An offline recipient: the sender hears at once, the reminder waits.
func TestOfflineRecipientTellsTheSenderAtOnceAndReminderWaits(t *testing.T) {
	r, sender, recipient := pair(t, 25000)
	id := sender.send([]string{recipient.member}, "AT-193 case 3: please reply", map[string]any{"reply_within_ms": 3000})
	r.requireGrace()
	replyBy := r.replyBy(id)
	recipient.wake(10*time.Second, "the request itself")
	recipient.turn()
	recipient.goOffline()
	sender.drain()
	waitFor(t, time.Until(replyBy)+atOnce, "the sender's notice", func() bool { return len(r.noticesOf("reply_overdue", id, recipient.member)) > 0 })
	overdue := exactly(t, r, 1, "reply_overdue", id, recipient.member)[0]
	reminder := exactly(t, r, 1, "reply_requested", id, recipient.member)[0]
	within(t, "sender notice", overdue.Created, replyBy.Add(-time.Second), replyBy.Add(atOnce))
	within(t, "reminder", reminder.Created, replyBy.Add(-time.Second), replyBy.Add(atOnce))
	if overdue.Body["presence"] != "offline" || overdue.Body["reminded"] != false {
		t.Fatalf("sender notice does not say offline and not reminded: %v", overdue.Body)
	}
	sender.wake(15*time.Second, "the sender's notice")
	if text := sender.inbox(); !strings.Contains(text, "They're offline") {
		t.Fatalf("the sender's inbox does not say the recipient is offline:\n%s", text)
	}
	sleepUntil(replyBy.Add(25*time.Second + 3*time.Second)) // past the end of the grace period
	exactly(t, r, 1, "reply_overdue", id, recipient.member) // no second sender notice later
	if got := exactly(t, r, 1, "reply_requested", id, recipient.member)[0]; got.State != "unread" {
		t.Fatalf("the reminder is %s while the recipient is offline, expected unread", got.State)
	}
	recipient.drain()
	recipient.reconnect()
	recipient.wake(30*time.Second, "the waiting reminder after the recipient reconnected")
	if text := recipient.inbox(); !strings.Contains(text, "asked for a reply by") {
		t.Fatalf("the reconnected recipient's inbox does not show the reminder:\n%s", text)
	}
	if extra := recipient.wakesWithin(3 * time.Second); len(extra) != 0 {
		t.Fatalf("the reminder woke the reconnected recipient %d more times", len(extra))
	}
	exactly(t, r, 1, "reply_overdue", id, recipient.member)
	exactly(t, r, 1, "reply_requested", id, recipient.member)
}

// 4. A paused recipient: the sender hears at once; unpausing wakes it once.
func TestPausedRecipientTellsTheSenderAtOnceAndUnpauseWakesIt(t *testing.T) {
	r, sender, recipient := pair(t, 25000)
	r.fence(recipient.member, "fence")
	id := sender.send([]string{recipient.member}, "AT-193 case 4: please reply", map[string]any{"reply_within_ms": 3000})
	r.requireGrace()
	replyBy := r.replyBy(id)
	sender.drain()
	waitFor(t, time.Until(replyBy)+atOnce, "the sender's notice", func() bool { return len(r.noticesOf("reply_overdue", id, recipient.member)) > 0 })
	overdue := exactly(t, r, 1, "reply_overdue", id, recipient.member)[0]
	reminder := exactly(t, r, 1, "reply_requested", id, recipient.member)[0]
	within(t, "sender notice", overdue.Created, replyBy.Add(-time.Second), replyBy.Add(atOnce))
	within(t, "reminder", reminder.Created, replyBy.Add(-time.Second), replyBy.Add(atOnce))
	if overdue.Body["paused"] != true || overdue.Body["presence"] != "online" || overdue.Body["reminded"] != false {
		t.Fatalf("sender notice does not say paused, online and not reminded: %v", overdue.Body)
	}
	sender.wake(15*time.Second, "the sender's notice")
	if text := sender.inbox(); !strings.Contains(text, "They're paused") {
		t.Fatalf("the sender's inbox does not say the recipient is paused:\n%s", text)
	}
	if woken := recipient.wakesWithin(3 * time.Second); len(woken) != 0 {
		t.Fatalf("a paused recipient was woken: %v", woken)
	}
	r.fence(recipient.member, "release")
	recipient.wake(20*time.Second, "the waiting reminder after unpause")
	if extra := recipient.wakesWithin(3 * time.Second); len(extra) != 0 {
		t.Fatalf("unpausing woke the recipient %d more times", len(extra))
	}
	sleepUntil(replyBy.Add(25*time.Second + 3*time.Second))
	exactly(t, r, 1, "reply_overdue", id, recipient.member)
	exactly(t, r, 1, "reply_requested", id, recipient.member)
}

// 5. The server is stopped across the deadline.
func TestServerStoppedAcrossTheDeadlineRunsTheDueStepOnce(t *testing.T) {
	r, sender, recipient := pair(t, 8000)
	id := sender.send([]string{recipient.member}, "AT-193 case 5: please reply", map[string]any{"reply_within_ms": 5000})
	r.requireGrace()
	replyBy := r.replyBy(id)
	recipient.wake(10*time.Second, "the request itself")
	recipient.turn()
	r.stop()
	sleepUntil(replyBy.Add(2 * time.Second))
	started := time.Now()
	r.start()
	waitFor(t, dueBound, "the reminder after the start", func() bool { return len(r.noticesOf("reply_requested", id, recipient.member)) > 0 })
	reminder := exactly(t, r, 1, "reply_requested", id, recipient.member)[0]
	within(t, "reminder", reminder.Created, started.Add(-time.Second), started.Add(dueBound))
	graceEnd := replyBy.Add(8 * time.Second)
	waitFor(t, time.Until(graceEnd)+dueBound, "the sender's notice", func() bool { return len(r.noticesOf("reply_overdue", id, recipient.member)) > 0 })
	exactly(t, r, 1, "reply_overdue", id, recipient.member)
	r.restart()
	time.Sleep(15 * time.Second)
	exactly(t, r, 1, "reply_requested", id, recipient.member)
	exactly(t, r, 1, "reply_overdue", id, recipient.member)
	_ = sender
}

// 6. The server is stopped across the end of the grace period.
func TestServerStoppedAcrossTheGraceRunsTheSenderNoticeOnce(t *testing.T) {
	r, sender, recipient := pair(t, 8000)
	id := sender.send([]string{recipient.member}, "AT-193 case 6: please reply", map[string]any{"reply_within_ms": 3000})
	r.requireGrace()
	replyBy := r.replyBy(id)
	recipient.wake(10*time.Second, "the request itself")
	recipient.turn()
	waitFor(t, 3*time.Second+dueBound, "the reminder", func() bool { return len(r.noticesOf("reply_requested", id, recipient.member)) > 0 })
	graceEnd := replyBy.Add(8 * time.Second)
	exactly(t, r, 0, "reply_overdue", id, recipient.member)
	r.stop()
	sleepUntil(graceEnd.Add(2 * time.Second))
	started := time.Now()
	r.start()
	waitFor(t, dueBound, "the sender's notice after the start", func() bool { return len(r.noticesOf("reply_overdue", id, recipient.member)) > 0 })
	overdue := exactly(t, r, 1, "reply_overdue", id, recipient.member)[0]
	within(t, "sender notice", overdue.Created, started.Add(-time.Second), started.Add(dueBound))
	time.Sleep(10 * time.Second)
	exactly(t, r, 1, "reply_overdue", id, recipient.member)
	exactly(t, r, 1, "reply_requested", id, recipient.member)
	sender.reconnectIfOffline()
	if got := strings.Count(sender.inbox(), "No reply from"); got != 1 {
		t.Fatalf("the sender's inbox shows %d notices, expected 1", got)
	}
}

// 7. Replies at the very moment of the deadline.
func TestRepliesRacingTheDeadlineNeverNotifyTheSender(t *testing.T) {
	r, sender, recipient := pair(t, 6000)
	const count = 12
	var messages [count]string
	for i := range messages {
		messages[i] = sender.send([]string{recipient.member}, "AT-193 case 7: race", map[string]any{"reply_within_ms": 2500})
	}
	r.requireGrace()
	var wg sync.WaitGroup
	results := make([]string, count)
	var last time.Time
	for i, id := range messages {
		replyBy := r.replyBy(id)
		if replyBy.After(last) {
			last = replyBy
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sleepUntil(replyBy.Add(time.Duration(i-count/2) * 25 * time.Millisecond))
			results[i] = recipient.sendRaw([]string{sender.member}, "AT-193 case 7: reply", map[string]any{"reply_to_message_id": id})
		}()
	}
	wg.Wait()
	for i, out := range results {
		if strings.HasPrefix(out, "ERROR") || messageID.FindString(out) == "" {
			t.Fatalf("reply %d was not admitted: %s", i, out)
		}
	}
	sleepUntil(last.Add(6*time.Second + 6*time.Second))
	for _, id := range messages {
		exactly(t, r, 0, "reply_overdue", id, recipient.member)
		reminders := r.noticesOf("reply_requested", id, recipient.member)
		if len(reminders) > 1 {
			t.Fatalf("%d reminders for %s: %v", len(reminders), id, ids(reminders))
		}
		for _, reminder := range reminders {
			if reminder.State != "acknowledged" {
				t.Fatalf("the reply left the reminder %s %s, expected acknowledged", reminder.ID, reminder.State)
			}
		}
		if state := r.show(id).replyState(t, recipient.member); state != "replied" {
			t.Fatalf("reply_state %q for %s, expected replied", state, id)
		}
	}
}

// 8. A person is not a deadline recipient: only the idle worker is reminded and
// reported; the owner receives nothing.
func TestPersonIsNotHeldToADeadlineOnlyTheWorkerIs(t *testing.T) {
	r, sender, worker := pair(t, 8000)
	owner := r.memberByName("Owner")
	if owner.ID == "" || owner.Presence != "offline" {
		t.Fatalf("FIXTURE: the room's owner is %+v, expected the human member, offline", owner)
	}
	id := sender.send([]string{owner.ID, worker.member}, "AT-193 case 8: please reply", map[string]any{"reply_within_ms": 3000})
	r.requireGrace()
	replyBy := r.replyBy(id) // the deadline is stored once, on the message both recipients see
	graceEnd := replyBy.Add(8 * time.Second)
	worker.wake(10*time.Second, "the request itself")
	worker.turn() // reads the request, ends the turn without replying
	// A person is outside the deadline: no reply state and no reply time, from
	// the start (A3 item 1).
	if state := r.show(id).of(t, owner.ID); state.ReplyState != nil || state.RepliedAt != nil {
		t.Fatalf("the owner has reply_state %v and replied_at %v, expected neither", state.ReplyState, state.RepliedAt)
	}
	waitFor(t, 3*time.Second+dueBound, "the worker's reminder", func() bool { return len(r.noticesOf("reply_requested", id, worker.member)) > 0 })
	exactly(t, r, 1, "reply_requested", id, worker.member)
	exactly(t, r, 0, "reply_requested", id, owner.ID) // nothing for the owner
	worker.wake(15*time.Second, "the reminder")
	worker.turn() // reads the reminder too, still no reply
	sender.drain()
	waitFor(t, time.Until(graceEnd)+dueBound, "the sender's notice about the worker", func() bool { return len(r.noticesOf("reply_overdue", id, worker.member)) > 0 })
	overdue := exactly(t, r, 1, "reply_overdue", id, worker.member)[0]
	within(t, "sender notice", overdue.Created, graceEnd.Add(-time.Second), graceEnd.Add(dueBound))
	if overdue.Owner != sender.member {
		t.Fatalf("the notice about the worker belongs to %s, expected the sender", overdue.Owner)
	}
	sender.wake(15*time.Second, "the sender's notice")
	time.Sleep(3 * time.Second)
	for range 3 {
		sender.inbox()
		worker.inbox()
	}
	// Whole-message totals: one reminder and one sender notice, both about the
	// worker; the owner owns no notice of any kind and has no overdue entry.
	exactly(t, r, 1, "reply_requested", id, "")
	exactly(t, r, 1, "reply_overdue", id, "")
	exactly(t, r, 0, "reply_overdue", id, owner.ID)
	for _, n := range r.notices() {
		if n.Owner == owner.ID {
			t.Fatalf("the owner was given a %s notice: %+v", n.Kind, n)
		}
	}
	if state := r.show(id).of(t, owner.ID); state.ReplyState != nil || state.RepliedAt != nil {
		t.Fatalf("after the grace period the owner has reply_state %v and replied_at %v, expected neither", state.ReplyState, state.RepliedAt)
	}
	if state := r.show(id).replyState(t, worker.member); state != "notified" {
		t.Fatalf("the worker's reply_state %q, expected notified", state)
	}
	if extra := sender.wakesWithin(2 * time.Second); len(extra) != 0 {
		t.Fatalf("the sender was woken %d more times", len(extra))
	}
}

package chat

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/waketrace"
)

// Wake-up frame values.
const (
	WakeNormal   = "normal"
	WakePriority = "priority"

	WakeReasonAdmission = "admission"
	WakeReasonReset     = "reset"
	WakeReasonReminder  = "reminder"
)

// wakeState is a member's wake-up state. It lives in memory:
// a restart makes every connector register its stream again, which is a
// reset. Nothing here is acknowledged by the connector.
type wakeState struct {
	normal   bool // a normal wake-up is outstanding
	priority bool // a priority wake-up is outstanding
	reminder LiveTimer
	// reminderToken identifies the armed reminder, so a callback that was
	// already queued when its timer stopped does nothing.
	reminderToken uint64
	coalesce      LiveTimer
	coalesceToken uint64
}

type pendingWake struct {
	memberID string
	kind     string
	bypass   bool
}

// queueWakeLocked records a wake-up trigger inside a write transaction. It is
// sent only after the transaction commits.
func (r *Repository) queueWakeLocked(memberID, kind string) {
	r.pendingWakes = append(r.pendingWakes, pendingWake{memberID: memberID, kind: kind})
}

func (r *Repository) queueMessageWakeLocked(memberID, priority string, bypass bool) {
	r.pendingWakes = append(r.pendingWakes, pendingWake{memberID: memberID, kind: priority, bypass: bypass})
}

// queueSettleLocked records, inside a write transaction, a member whose
// unread entries it acknowledged or closed. It is settled only after commit.
func (r *Repository) queueSettleLocked(memberID string) {
	r.pendingSettles = append(r.pendingSettles, memberID)
}

// flushWakesLocked settles the members a committed transaction left with
// nothing unread, then sends the wake-ups it triggered. Both belong to the
// server, not to the caller: a request canceled after its commit must not
// lose them.
func (r *Repository) flushWakesLocked(ctx context.Context) {
	pending := r.pendingWakes
	settles := r.pendingSettles
	r.pendingWakes, r.pendingSettles = nil, nil
	ctx = context.WithoutCancel(ctx)
	settled := make(map[string]bool, len(settles))
	for _, memberID := range settles {
		if !settled[memberID] {
			settled[memberID] = true
			r.settleWakeIfReadLocked(ctx, memberID)
		}
	}
	for _, wake := range pending {
		r.admitWakeLocked(ctx, wake)
	}
}

func (r *Repository) admitWakeLocked(ctx context.Context, wake pendingWake) {
	state := r.wakeStateLocked(wake.memberID)
	if wake.kind == "low" && r.settings.LowWakeAfterMS > 0 {
		r.armReminderLocked(wake.memberID, state)
		return
	}
	if wake.kind == "urgent" || wake.kind == "low" {
		if wake.kind == "urgent" {
			wake.kind = WakePriority
		} else {
			wake.kind = WakeNormal
		}
	}
	if wake.kind == WakePriority || wake.bypass {
		r.stopCoalesceLocked(state)
		kind := wake.kind
		if wake.bypass && kind != WakePriority {
			kind = WakeNormal
		}
		r.wakeLocked(ctx, wake.memberID, kind, WakeReasonAdmission)
		return
	}
	if r.settings.WakeCoalesceMS <= 0 {
		r.wakeLocked(ctx, wake.memberID, wake.kind, WakeReasonAdmission)
		return
	}
	if state.normal || state.priority || state.coalesce != nil {
		return
	}
	state.coalesceToken++
	token := state.coalesceToken
	delay := time.Duration(r.settings.WakeCoalesceMS) * time.Millisecond
	state.coalesce = r.live.config.AfterFunc(delay, func() { r.fireCoalesce(wake.memberID, token) })
}

func (r *Repository) wakeStateLocked(memberID string) *wakeState {
	state := r.wakes[memberID]
	if state == nil {
		state = &wakeState{}
		r.wakes[memberID] = state
	}
	return state
}

// wakeLocked sends one wake-up of the given kind unless one of that kind is
// outstanding. An outstanding normal wake-up never suppresses a priority one.
func (r *Repository) wakeLocked(ctx context.Context, memberID, kind, reason string) {
	state := r.wakeStateLocked(memberID)
	if (kind == WakePriority && state.priority) || (kind == WakeNormal && state.normal) {
		waketrace.Emit(waketrace.Record{Component: "server", Stage: "suppressed", MemberID: memberID, Kind: kind, Reason: reason})
		return
	}
	if r.sendWakeLocked(ctx, memberID, kind, reason) {
		if kind == WakePriority {
			state.priority = true
		} else {
			state.normal = true
		}
		r.armReminderLocked(memberID, state)
	}
}

// resetWakeLocked ends every outstanding wake-up and wakes again if anything
// is unread: on stream registration, unpause and the reminder.
func (r *Repository) resetWakeLocked(ctx context.Context, memberID, reason string) {
	state := r.wakeStateLocked(memberID)
	r.stopCoalesceLocked(state)
	state.normal, state.priority = false, false
	kind, eligible := r.wakeEligibilityLocked(ctx, memberID)
	if !eligible {
		var pendingLow bool
		err := r.store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mailbox_entries
WHERE recipient_member_id=? AND state='unread' AND priority='low' AND low_woken=0)`, memberID).Scan(&pendingLow)
		if err == nil && pendingLow {
			r.armReminderLocked(memberID, state)
		} else {
			r.stopReminderLocked(state)
		}
		return
	}
	if r.sendWakeLocked(ctx, memberID, kind, reason) {
		// A priority reset also covers the unread normal entries; a normal
		// reset never pre-empts a later priority wake-up.
		state.normal = true
		state.priority = kind == WakePriority
		r.armReminderLocked(memberID, state)
	}
}

// NoteInboxRead durably covers only the low messages actually returned to the
// member's current session, then ends its outstanding wake-ups. Reads by other
// sessions change nothing.
func (r *Repository) NoteInboxRead(ctx context.Context, memberID, sessionID string, messageIDs []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.live.currentSession(memberID)
	if !ok || current != sessionID {
		return nil
	}
	if len(messageIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(messageIDs)), ",")
		arguments := make([]any, 0, len(messageIDs)+1)
		arguments = append(arguments, memberID)
		for _, id := range messageIDs {
			arguments = append(arguments, id)
		}
		tx, err := r.store.BeginWrite(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE mailbox_entries SET low_woken=1
WHERE recipient_member_id=? AND state='unread' AND priority='low' AND message_id IN (%s)`, placeholders), arguments...); err != nil {
			return fmt.Errorf("cover low inbox entries: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit low inbox coverage: %w", err)
		}
	}
	if state := r.wakes[memberID]; state != nil {
		state.normal, state.priority = false, false
		r.stopCoalesceLocked(state)
	}
	return nil
}

// settleWakeIfReadLocked ends a member's outstanding wake-ups once nothing is
// unread, after an acknowledgment or a closure committed. A connector may drop a held hint whose mail was acknowledged before
// it could be submitted, and the agent then has no reason to list its inbox;
// without this, the outstanding flag would suppress the next normal wake-up
// until the reminder.
//
// Decision: settle on zero unread after an acknowledgment or closure. Serves: the next
// admission always wakes an agent that has handled everything. Evidence: on
// 2026-10-11 a Codex BYOC agent missed three normal messages after its
// connector correctly dropped a stale reminder hint. Alternatives: connectors
// report dropped hints (a receipt channel the content-free design avoids), or
// stop dropping stale hints (the stale-notification bug). Cost: one summary
// read per acknowledgment.
func (r *Repository) settleWakeIfReadLocked(ctx context.Context, memberID string) {
	state := r.wakes[memberID]
	if state == nil || (!state.normal && !state.priority && state.reminder == nil) {
		return
	}
	// Settling is server-owned post-commit cleanup, never the caller's.
	summary, ok := r.wakeSummaryLocked(context.WithoutCancel(ctx), memberID)
	if !ok || summary.Counts.UnreadTotal != 0 {
		return
	}
	state.normal, state.priority = false, false
	r.stopReminderLocked(state)
	waketrace.Emit(waketrace.Record{Component: "server", Stage: "settled_empty", MemberID: memberID})
}

func (r *Repository) wakeSummaryLocked(ctx context.Context, memberID string) (InboxSummary, bool) {
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return InboxSummary{}, false
	}
	defer tx.Rollback() //nolint:errcheck
	summary, err := inboxSummaryTx(ctx, tx, memberID)
	return summary, err == nil
}

// sendWakeLocked emits a frame to the member's current session if the member
// is an online agent that is not paused and has something unread.
func (r *Repository) sendWakeLocked(ctx context.Context, memberID, kind, reason string) bool {
	sessionID, online := r.live.currentSession(memberID)
	if !online {
		return false
	}
	var agent, fenced bool
	if err := r.store.DB().QueryRowContext(ctx, `SELECT
  EXISTS(SELECT 1 FROM members WHERE member_id = ?1 AND kind = 'agent' AND status = 'active'),
  EXISTS(SELECT 1 FROM managed_delivery_fences WHERE member_id = ?1 AND state = 'fenced')`, memberID).Scan(&agent, &fenced); err != nil {
		return false
	}
	if !agent || fenced {
		return false
	}
	summary, ok := r.wakeSummaryLocked(ctx, memberID)
	if !ok || summary.Counts.UnreadTotal == 0 {
		return false
	}
	frame := MailboxWake{Type: "mailbox.wake", MemberID: memberID, SessionID: sessionID, Kind: kind, Reason: reason,
		UnreadTotal: summary.Counts.UnreadTotal, UnreadPriority: summary.Counts.UnreadPriority,
		UnreadNotices: summary.Counts.UnreadNotices, Senders: summary.Senders, PriorityIDs: summary.PriorityIDs,
		More: summary.More}
	if frame.Senders == nil {
		frame.Senders = []SenderHint{}
	}
	if frame.PriorityIDs == nil {
		frame.PriorityIDs = []string{}
	}
	// Decision: claim low coverage before the in-memory enqueue as an at-most-once
	// wake-attempt boundary. Serves: quota safety by avoiding duplicate model
	// attempts. Evidence: the database and live memory cannot commit atomically,
	// while the unread entry itself survives a process crash. Alternatives:
	// enqueue-first can duplicate after a crash; a durable outbox is disproportionate
	// here. Cost: a crash in the small post-claim window can defer the automatic low
	// wake until a natural inbox read.
	emitted := r.live.emitToSessionAfter(sessionID, LiveEvent{Kind: "mailbox.wake", Wake: &frame}, func() bool {
		_, err := r.store.DB().ExecContext(context.WithoutCancel(ctx), `UPDATE mailbox_entries SET low_woken=1
WHERE recipient_member_id=? AND state='unread' AND priority='low'`, memberID)
		return err == nil
	})
	if emitted {
		waketrace.Emit(waketrace.Record{Component: "server", Stage: "emitted", MemberID: memberID, SessionID: sessionID,
			Kind: kind, Reason: reason, UnreadTotal: frame.UnreadTotal, UnreadPriority: frame.UnreadPriority})
	}
	return emitted
}

func (r *Repository) wakeEligibilityLocked(ctx context.Context, memberID string) (string, bool) {
	cutoff := r.now().Add(-time.Duration(r.settings.LowWakeAfterMS) * time.Millisecond).UnixMicro()
	var priority, eligible bool
	err := r.store.DB().QueryRowContext(ctx, `SELECT
EXISTS(SELECT 1 FROM mailbox_entries WHERE recipient_member_id=?1 AND state='unread' AND priority='urgent'),
EXISTS(SELECT 1 FROM mailbox_notices WHERE owner_member_id=?1 AND state='unread') OR
EXISTS(SELECT 1 FROM mailbox_entries e JOIN messages m ON m.message_id=e.message_id
 WHERE e.recipient_member_id=?1 AND e.state='unread' AND
 (e.priority='normal' OR e.priority='urgent' OR ?2=0 OR (e.priority='low' AND e.low_woken=0 AND m.created_at_us<=?3)))`, memberID, r.settings.LowWakeAfterMS, cutoff).Scan(&priority, &eligible)
	if err != nil || !eligible {
		return "", false
	}
	if priority {
		return WakePriority, true
	}
	return WakeNormal, true
}

// armReminderLocked starts the member's reminder if the setting enables one
// and none is running.
func (r *Repository) armReminderLocked(memberID string, state *wakeState) {
	interval := time.Duration(r.settings.WakeReminderIntervalMS) * time.Millisecond
	if interval <= 0 || state.reminder != nil {
		return
	}
	state.reminderToken++
	token := state.reminderToken
	state.reminder = r.live.config.AfterFunc(interval, func() { r.fireReminder(memberID, token) })
}

func (r *Repository) stopReminderLocked(state *wakeState) {
	if state.reminder != nil {
		state.reminder.Stop()
		state.reminder = nil
	}
	state.reminderToken++
}

func (r *Repository) stopCoalesceLocked(state *wakeState) {
	if state.coalesce != nil {
		state.coalesce.Stop()
		state.coalesce = nil
	}
	state.coalesceToken++
}

func (r *Repository) fireCoalesce(memberID string, token uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.wakes[memberID]
	if state == nil || state.coalesceToken != token {
		return
	}
	state.coalesce = nil
	if !r.drainRequested.Load() {
		r.wakeLocked(context.Background(), memberID, WakeNormal, WakeReasonAdmission)
	}
}

func (r *Repository) fireReminder(memberID string, token uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.wakes[memberID]
	if state == nil || state.reminderToken != token {
		return
	}
	state.reminder = nil
	if r.drainRequested.Load() {
		return
	}
	r.resetWakeLocked(context.Background(), memberID, WakeReasonReminder)
}

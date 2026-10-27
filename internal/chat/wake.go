package chat

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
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
)

// wakeState is a member's single batch timer. It lives in memory: a restart
// recomputes the batch from durable rows when the connector registers its
// stream again.
type wakeState struct {
	timer LiveTimer
	// token identifies the armed timer, so a callback that was already
	// queued when the timer was stopped or re-armed does nothing.
	token uint64
}

// batchItem is one unread mailbox entry or notice that no wake has covered.
type batchItem struct {
	id        string
	sequence  int64
	createdUS int64
	priority  string
}

// queueBatchLocked records, inside a write transaction, a member whose batch
// the transaction changed: an admitted message, a notice, an acknowledgment
// or a closure. The batch is recomputed only after the transaction commits.
func (r *Repository) queueBatchLocked(memberID string) {
	r.pendingBatches = append(r.pendingBatches, memberID)
}

// flushWakesLocked recomputes the batch of every member a committed
// transaction changed. The recomputation belongs to the server, not to the
// caller: a request canceled after its commit must not lose it.
func (r *Repository) flushWakesLocked(ctx context.Context) {
	pending := r.pendingBatches
	r.pendingBatches = nil
	ctx = context.WithoutCancel(ctx)
	done := make(map[string]bool, len(pending))
	for _, memberID := range pending {
		if !done[memberID] {
			done[memberID] = true
			r.evaluateBatchLocked(ctx, memberID, WakeReasonAdmission)
		}
	}
}

func (r *Repository) wakeStateLocked(memberID string) *wakeState {
	state := r.wakes[memberID]
	if state == nil {
		state = &wakeState{}
		r.wakes[memberID] = state
	}
	return state
}

func (r *Repository) stopBatchTimerLocked(state *wakeState) {
	if state.timer != nil {
		state.timer.Stop()
		state.timer = nil
	}
	state.token++
}

// resetWakeLocked recomputes the member's batch on stream registration and
// unpause. Entries a wake already covered stay quiet: a lost wake is repaired
// only by a later batch or by reading the inbox.
func (r *Repository) resetWakeLocked(ctx context.Context, memberID, reason string) {
	r.evaluateBatchLocked(ctx, memberID, reason)
}

// evaluateBatchLocked is the one transition every trigger runs through. It
// drops the member's timer, rebuilds the batch from durable rows, and either
// wakes now when the batch is due and the member can be woken, or arms the
// single timer to the batch due time.
//
// Decision: derive the batch and its due time from durable rows at every
// trigger instead of keeping them in memory. Serves: a restart, an
// acknowledgment, a closure and a partial read all reach the same answer.
// Evidence: each of those changes the later-entry counts the due time uses.
// Alternative: adjust an in-memory deadline per event, which drifts from the
// rows after any missed event. Cost: one batch query per trigger.
//
// Urgent mail is never postponed by amendments: its wake is immediate.
func (r *Repository) evaluateBatchLocked(ctx context.Context, memberID, reason string) {
	state := r.wakeStateLocked(memberID)
	r.stopBatchTimerLocked(state)
	if r.drainRequested.Load() {
		return
	}
	items, err := r.loadBatchLocked(ctx, memberID)
	if err != nil || len(items) == 0 {
		return
	}
	due, hasDue, urgent := r.batchDue(items)
	if !hasDue {
		return
	}
	// An offline or paused recipient keeps its durable uncovered batch and
	// has no timer; registration and unpause evaluate it again.
	sessionID, ok := r.wakeTargetLocked(ctx, memberID)
	if !ok {
		return
	}
	wait := time.UnixMicro(due).Sub(r.now())
	if wait <= 0 {
		r.emitBatchLocked(ctx, memberID, sessionID, urgent, reason)
		return
	}
	state.token++
	token := state.token
	state.timer = r.live.config.AfterFunc(wait, func() { r.fireBatch(memberID, token) })
}

func (r *Repository) fireBatch(memberID string, token uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.wakes[memberID]
	if state == nil || state.token != token || state.timer == nil {
		return
	}
	state.timer = nil
	r.evaluateBatchLocked(context.Background(), memberID, WakeReasonAdmission)
}

// loadBatchLocked returns the member's uncovered unread entries and notices
// in project-sequence order.
func (r *Repository) loadBatchLocked(ctx context.Context, memberID string) ([]batchItem, error) {
	rows, err := r.store.DB().QueryContext(ctx, `SELECT e.message_id, e.sequence, m.created_at_us, e.priority
FROM mailbox_entries e JOIN messages m ON m.message_id = e.message_id
WHERE e.recipient_member_id = ?1 AND e.state = 'unread' AND e.wake_covered_at_us IS NULL
UNION ALL
SELECT notice_id, sequence, created_at_us, 'normal'
FROM mailbox_notices WHERE owner_member_id = ?1 AND state = 'unread' AND wake_covered_at_us IS NULL`, memberID)
	if err != nil {
		return nil, fmt.Errorf("load wake batch: %w", err)
	}
	defer rows.Close()
	var items []batchItem
	for rows.Next() {
		var item batchItem
		if err := rows.Scan(&item.id, &item.sequence, &item.createdUS, &item.priority); err != nil {
			return nil, fmt.Errorf("scan wake batch: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].sequence < items[j].sequence })
	return items, nil
}

// batchDue returns the earliest entry due time in microseconds and whether
// the batch contains urgent mail. An entry is due at its creation plus its
// priority's delay plus one amendment for each later batch item, capped at
// max_amendments. Later means a higher project sequence, never a later
// timestamp. A low entry with no delay has no due time of its own.
func (r *Repository) batchDue(items []batchItem) (due int64, hasDue, urgent bool) {
	for index, item := range items {
		var delayMS int64
		switch item.priority {
		case "urgent":
			urgent = true
		case "low":
			if r.settings.Get().LowDelayMS < 0 {
				continue
			}
			delayMS = r.settings.Get().LowDelayMS
		default:
			delayMS = r.settings.Get().NormalDelayMS
		}
		if item.priority != "urgent" {
			later := int64(len(items) - 1 - index)
			delayMS += r.settings.Get().AmendMS * min(later, r.settings.Get().MaxAmendments)
		}
		at := item.createdUS + delayMS*1000
		if !hasDue || at < due {
			due, hasDue = at, true
		}
	}
	return due, hasDue, urgent
}

// emitBatchLocked commits coverage of the whole batch and then enqueues one
// wake. Coverage comes first: a crash between the two leaves mail
// unannounced but unread, and never produces a second model turn for one
// batch.
//
// Decision: commit coverage before the in-memory enqueue, the at-most-one
// wake-attempt boundary. Serves: quota safety. Evidence: the database and
// live memory cannot commit atomically, while the unread entries survive a
// crash. Alternative: enqueue first, which duplicates a wake after a crash.
// Cost: a crash in that window defers the announcement to the next batch or
// inbox read.
func (r *Repository) emitBatchLocked(ctx context.Context, memberID, sessionID string, urgent bool, reason string) {
	summary, ok := r.wakeSummaryLocked(ctx, memberID)
	if !ok || summary.Counts.UnreadTotal == 0 {
		return
	}
	kind := WakeNormal
	if urgent {
		kind = WakePriority
	}
	wakeID, err := r.prepareWakeCorrelationLocked(context.WithoutCancel(ctx), memberID, sessionID, kind)
	if err != nil {
		return
	}
	frame := MailboxWake{WakeID: wakeID, Type: "mailbox.wake", MemberID: memberID, SessionID: sessionID, Kind: kind, Reason: reason,
		UnreadTotal: summary.Counts.UnreadTotal, UnreadPriority: summary.Counts.UnreadPriority,
		UnreadNotices: summary.Counts.UnreadNotices, Senders: summary.Senders, PriorityIDs: summary.PriorityIDs,
		More: summary.More}
	if frame.Senders == nil {
		frame.Senders = []SenderHint{}
	}
	if frame.PriorityIDs == nil {
		frame.PriorityIDs = []string{}
	}
	emitted := r.live.emitToSessionAfter(sessionID, LiveEvent{Kind: "mailbox.wake", Wake: &frame}, func() bool {
		return r.coverBatchLocked(context.WithoutCancel(ctx), memberID, nil, nil) == nil
	})
	if emitted {
		r.armWakeCorrelationLocked(context.WithoutCancel(ctx), memberID, sessionID, kind, wakeID)
		waketrace.Emit(waketrace.Record{Component: "server", Stage: "emitted", MemberID: memberID, SessionID: sessionID,
			Kind: kind, Reason: reason, UnreadTotal: frame.UnreadTotal, UnreadPriority: frame.UnreadPriority})
	}
}

// coverBatchLocked durably marks uncovered unread entries and notices as
// covered in one transaction: the given IDs, or the whole batch when both
// lists are nil.
func (r *Repository) coverBatchLocked(ctx context.Context, memberID string, messageIDs, noticeIDs []string) error {
	all := messageIDs == nil && noticeIDs == nil
	if !all && len(messageIDs) == 0 && len(noticeIDs) == 0 {
		return nil
	}
	tx, err := r.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	now := r.clock.Now().UTC().UnixMicro()
	entryFilter, noticeFilter := "", ""
	entryArguments := []any{now, memberID}
	noticeArguments := []any{now, memberID}
	if !all {
		entryFilter, entryArguments = coverFilter("message_id", messageIDs, entryArguments)
		noticeFilter, noticeArguments = coverFilter("notice_id", noticeIDs, noticeArguments)
	}
	if !all && len(messageIDs) == 0 {
		entryFilter = " AND 0"
	}
	if !all && len(noticeIDs) == 0 {
		noticeFilter = " AND 0"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mailbox_entries SET wake_covered_at_us = ?
WHERE recipient_member_id = ? AND state = 'unread' AND wake_covered_at_us IS NULL`+entryFilter, entryArguments...); err != nil {
		return fmt.Errorf("cover mailbox entries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mailbox_notices SET wake_covered_at_us = ?
WHERE owner_member_id = ? AND state = 'unread' AND wake_covered_at_us IS NULL`+noticeFilter, noticeArguments...); err != nil {
		return fmt.Errorf("cover mailbox notices: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit wake coverage: %w", err)
	}
	return nil
}

func coverFilter(column string, ids []string, arguments []any) (string, []any) {
	if len(ids) == 0 {
		return "", arguments
	}
	for _, id := range ids {
		arguments = append(arguments, id)
	}
	return fmt.Sprintf(" AND %s IN (%s)", column, strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")), arguments
}

// NoteInboxRead durably covers only the messages and notices actually
// presented to the member's current session, then recomputes the rest of the
// batch. Entries a channel filter or a page left out stay uncovered and keep
// driving the timer. Reads by other sessions change nothing.
func (r *Repository) NoteInboxRead(ctx context.Context, memberID, sessionID string, messageIDs, noticeIDs []string, foreground ...bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.live.currentSession(memberID)
	if !ok || current != sessionID {
		return nil
	}
	if len(messageIDs) > 0 || len(noticeIDs) > 0 {
		if err := r.coverBatchLocked(ctx, memberID, orEmpty(messageIDs), orEmpty(noticeIDs)); err != nil {
			return err
		}
	}
	if len(foreground) == 0 || foreground[0] {
		if err := r.clearWakeIncidentLocked(ctx, memberID); err != nil {
			return err
		}
	}
	r.evaluateBatchLocked(context.WithoutCancel(ctx), memberID, WakeReasonAdmission)
	return nil
}

func orEmpty(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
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

// wakeTargetLocked returns the member's current session when the member is an
// online, unpaused, active agent that can be woken.
func (r *Repository) wakeTargetLocked(ctx context.Context, memberID string) (string, bool) {
	sessionID, online := r.live.currentSession(memberID)
	if !online {
		return "", false
	}
	var agent, fenced bool
	if err := r.store.DB().QueryRowContext(ctx, `SELECT
  EXISTS(SELECT 1 FROM members WHERE member_id = ?1 AND kind = 'agent' AND status = 'active'),
  EXISTS(SELECT 1 FROM managed_delivery_fences WHERE member_id = ?1 AND state = 'fenced')`, memberID).Scan(&agent, &fenced); err != nil {
		return "", false
	}
	return sessionID, agent && !fenced
}

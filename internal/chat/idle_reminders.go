package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

// The idle pass (AT-459, room.md section 11): an agent that is idle with no
// background work while it owes a reply is reminded once; if it stays idle the
// sender is told once. It changes no reply_state. What was reminded or noticed
// is kept in memory only: after a restart a receipt may be reminded once more.

const idleReminderSuffix = "\nIf you're waiting on work, run it as a background task your app tracks, so it wakes you."

// idleCandidatesQuery reads open deadlines (through the existing partial
// index) for active, unpaused agents whose worker is idle with no background
// work, stopped, or needing attention. Nothing else is read.
const idleCandidatesQuery = `SELECT e.message_id,e.member_id,m.sender_member_id,m.content_text,e.open_reply_by_us,m.created_at_us,w.state,w.reported_at_us
FROM message_receipts e INDEXED BY message_receipts_open_deadline
JOIN messages m ON m.message_id=e.message_id
JOIN worker_reports w ON w.member_id=e.member_id
JOIN members mem ON mem.member_id=e.member_id AND mem.status='active' AND mem.kind='agent'
JOIN agent_members a ON a.member_id=e.member_id AND coalesce(a.mail_paused,0)=0
WHERE e.owes_reply=1 AND e.open_reply_by_us IS NOT NULL
AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=m.channel_id)
AND ((w.state='running' AND w.sub_state='idle' AND coalesce(json_extract(w.detail_json,'$.background_tasks'),0)=0) OR w.state IN ('stopped','needs_you'))
ORDER BY e.open_reply_by_us,e.message_id,e.member_id`

type idleCandidate struct {
	messageID, recipientID, senderID, text string
	replyBy, admitted                      int64
	state                                  string
	reportedAt                             time.Time
}

type idleMarks struct {
	remindedAt time.Time // zero: no reminder yet
	noticed    bool      // the sender's notice or stopped text was sent
}

func idleKey(messageID, memberID string) string { return messageID + "/" + memberID }

func isQuiet(state string, subState *string, background int) bool {
	return state == "running" && subState != nil && *subState == "idle" && background == 0
}

type idleAction int

const (
	idleNone idleAction = iota
	idleRemind
	idleNotice
	idleStoppedNotice
)

// idleTimes carries the idle settings one evaluation reads: the two waits and
// the two switches (room.md section 11, I-3 to I-5, B-1 to B-4).
type idleTimes struct {
	reminder, notice   time.Duration
	remindOn, noticeOn bool
}

func idleTimesFrom(cfg settings.Settings) idleTimes {
	return idleTimes{
		reminder: time.Duration(cfg.IdleReminderAfterMS) * time.Millisecond,
		notice:   time.Duration(cfg.IdleNoticeAfterMS) * time.Millisecond,
		remindOn: cfg.IdleReminder, noticeOn: cfg.IdleNotice,
	}
}

// evalIdle decides what one candidate needs now and, when nothing, when it
// next needs something (zero: never). It reads the switches on every call, so
// turning one on or off applies at the next pass as if it had always been so.
func evalIdle(c idleCandidate, start time.Time, marks idleMarks, now time.Time, t idleTimes) (idleAction, time.Time) {
	base := fromUnixMicro(c.admitted)
	if start.After(base) {
		base = start
	}
	if c.state != "running" {
		if marks.noticed {
			return idleNone, time.Time{}
		}
		// I-5, B-3: the sender's text goes only while the notice is on.
		if !t.noticeOn {
			return idleNone, time.Time{}
		}
		wait := t.notice
		if t.remindOn {
			wait = t.reminder
		}
		at := base.Add(wait)
		if t.remindOn && !marks.remindedAt.IsZero() {
			if later := marks.remindedAt.Add(t.notice); later.Before(at) {
				at = later
			}
		}
		if now.Before(at) {
			return idleNone, at
		}
		return idleStoppedNotice, time.Time{}
	}
	if t.remindOn && marks.remindedAt.IsZero() {
		if at := base.Add(t.reminder); now.Before(at) {
			return idleNone, at
		}
		return idleRemind, time.Time{}
	}
	// A sent notice only deduplicates the sender's mail; an unsent reminder
	// stays available (B-4).
	if marks.noticed || !t.noticeOn {
		return idleNone, time.Time{}
	}
	// I-4, B-2: the notice goes the first time the member is quiet at or
	// after the notice wait, counted from the reminder, or from the start
	// point while reminders are off; a busy turn in between doesn't cancel it.
	from := marks.remindedAt
	if !t.remindOn || from.IsZero() {
		from = base
	}
	if at := from.Add(t.notice); now.Before(at) {
		return idleNone, at
	}
	return idleNotice, time.Time{}
}

// idleCategory is the condition the idle pass waits on: "quiet" (idle with no
// background work), "stopped" or "needs_you"; "" for every other state.
func idleCategory(state string, subState *string, background int) string {
	switch {
	case isQuiet(state, subState, background):
		return "quiet"
	case state == "stopped" || state == "needs_you":
		return state
	}
	return ""
}

// idleSince is when a member entered its idle category, kept in memory.
type idleSince struct {
	category string
	at       time.Time
}

// trackQuietLocked keeps when a member entered its idle category across
// further reports that leave it there (room.md section 11, I-1, I-5).
func (r *Repository) trackQuietLocked(memberID string, stored *Worker, report WorkerReport) {
	if r.idleQuietSince == nil {
		r.idleQuietSince = make(map[string]idleSince)
	}
	category := idleCategory(report.State, report.SubState, report.BackgroundTasks)
	if category == "" {
		delete(r.idleQuietSince, memberID)
		return
	}
	if stored == nil || idleCategory(stored.State, stored.SubState, stored.backgroundTasks) != category {
		r.idleQuietSince[memberID] = idleSince{category, r.now()}
	}
}

// idleStartLocked is when the candidate's member entered its category. With no
// entry (the room just started) it is seeded once from the stored report time
// and then kept (I-8).
func (r *Repository) idleStartLocked(c idleCandidate) time.Time {
	category := "quiet"
	if c.state != "running" {
		category = c.state
	}
	if r.idleQuietSince == nil {
		r.idleQuietSince = make(map[string]idleSince)
	}
	if entry, ok := r.idleQuietSince[c.recipientID]; ok && entry.category == category {
		return entry.at
	}
	r.idleQuietSince[c.recipientID] = idleSince{category, c.reportedAt}
	return c.reportedAt
}

// ReconcileIdleReminders runs one idle pass.
func (r *Repository) ReconcileIdleReminders(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return ErrServerStopping
	}
	return r.idlePassLocked(ctx)
}

func (r *Repository) idlePassLocked(ctx context.Context) error {
	times := idleTimesFrom(r.settings.Get())
	if !times.remindOn && !times.noticeOn {
		// B-4: with both switches off the pass sends nothing and waits on nothing.
		r.armIdleAt(time.Time{})
		return nil
	}
	rows, err := r.store.DB().QueryContext(ctx, idleCandidatesQuery)
	if err != nil {
		r.armIdleRetry()
		return fmt.Errorf("list idle candidates: %w", err)
	}
	var items []idleCandidate
	for rows.Next() {
		var c idleCandidate
		var reported int64
		if err := rows.Scan(&c.messageID, &c.recipientID, &c.senderID, &c.text, &c.replyBy, &c.admitted, &c.state, &reported); err != nil {
			rows.Close()
			r.armIdleRetry()
			return err
		}
		c.reportedAt = fromUnixMicro(reported)
		items = append(items, c)
	}
	err = rows.Err()
	if closeErr := rows.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		r.armIdleRetry()
		return err
	}
	if r.idleMarks == nil {
		r.idleMarks = make(map[string]idleMarks)
	}
	now := r.now()
	var next time.Time
	var failures []error
	for _, c := range items {
		key := idleKey(c.messageID, c.recipientID)
		marks := r.idleMarks[key]
		action, at := evalIdle(c, r.idleStartLocked(c), marks, now, times)
		switch action {
		case idleNone:
			if !at.IsZero() && (next.IsZero() || at.Before(next)) {
				next = at
			}
			continue
		}
		err := r.withWrite(ctx, func(tx *sql.Tx) error { return r.sendIdleMailTx(ctx, tx, c, action) })
		if err != nil {
			r.reportReplyDeadlineError(fmt.Errorf("idle %s/%s: %w", c.messageID, c.recipientID, err))
			failures = append(failures, err)
			continue
		}
		if action == idleRemind {
			marks.remindedAt = now
			if at := now.Add(times.notice); times.noticeOn && (next.IsZero() || at.Before(next)) {
				next = at
			}
		} else {
			marks.noticed = true
		}
		r.idleMarks[key] = marks
	}
	r.pruneIdleMarksLocked(ctx)
	if len(failures) > 0 {
		r.armIdleRetry()
		return errors.Join(failures...)
	}
	r.armIdleAt(next)
	return nil
}

// pruneIdleMarksLocked drops marks of receipts that are no longer open.
func (r *Repository) pruneIdleMarksLocked(ctx context.Context) {
	for key := range r.idleMarks {
		var messageID, memberID string
		for i := range key {
			if key[i] == '/' {
				messageID, memberID = key[:i], key[i+1:]
				break
			}
		}
		var one int
		err := r.store.DB().QueryRowContext(ctx, `SELECT 1 FROM message_receipts WHERE message_id=? AND member_id=? AND owes_reply=1 AND open_reply_by_us IS NOT NULL`, messageID, memberID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			delete(r.idleMarks, key)
		}
	}
}

func (r *Repository) sendIdleMailTx(ctx context.Context, tx *sql.Tx, c idleCandidate, action idleAction) error {
	recipient, err := getMemberTx(ctx, tx, c.recipientID, "")
	if err != nil {
		return err
	}
	if err := r.projectMemberLocked(ctx, tx, &recipient); err != nil {
		return err
	}
	sender, err := getMemberTx(ctx, tx, c.senderID, "")
	if err != nil {
		return err
	}
	recipientLabel, err := memberLabel(ctx, tx, recipient.ID, recipient.DisplayName)
	if err != nil {
		return err
	}
	due := fromUnixMicro(c.replyBy).UTC().Format(time.RFC3339)
	switch action {
	case idleRemind:
		senderLabel, err := memberLabel(ctx, tx, sender.ID, sender.DisplayName)
		if err != nil {
			return err
		}
		prefix := fmt.Sprintf("Idle with a reply owed to %s for message %s, due %s: ", senderLabel, c.messageID, due)
		return r.sendTeamupMailSuffixTx(ctx, tx, recipient.ID, c.messageID, prefix, c.text, idleReminderSuffix)
	case idleNotice:
		prefix := fmt.Sprintf("%s is still idle and hasn't replied to message %s, due %s: ", recipientLabel, c.messageID, due)
		return r.sendTeamupMailTx(ctx, tx, sender.ID, c.messageID, prefix, c.text)
	default:
		reason := deadlineReason(recipient)
		if reason == "" {
			return nil
		}
		prefix := fmt.Sprintf("%s is %s and hasn't replied to message %s, due %s: ", recipientLabel, reason, c.messageID, due)
		return r.sendTeamupMailTx(ctx, tx, sender.ID, c.messageID, prefix, c.text)
	}
}

// scheduleIdlePass arms the one idle timer for the earliest waiting
// reminder, notice or stopped text. It is called wherever the set of open
// deadlines, a worker report or an idle setting can change.
func (r *Repository) scheduleIdlePass() {
	if r.drainRequested.Load() {
		return
	}
	times := idleTimesFrom(r.settings.Get())
	if !times.remindOn && !times.noticeOn {
		r.armIdleAt(time.Time{})
		return
	}
	rows, err := r.store.DB().Query(idleCandidatesQuery)
	if err != nil {
		r.reportReplyDeadlineError(err)
		r.armIdleRetry()
		return
	}
	var items []idleCandidate
	for rows.Next() {
		var c idleCandidate
		var reported int64
		if err := rows.Scan(&c.messageID, &c.recipientID, &c.senderID, &c.text, &c.replyBy, &c.admitted, &c.state, &reported); err != nil {
			rows.Close()
			r.reportReplyDeadlineError(err)
			r.armIdleRetry()
			return
		}
		c.reportedAt = fromUnixMicro(reported)
		items = append(items, c)
	}
	rows.Close()
	now := r.clock.Now().UTC()
	var next time.Time
	for _, c := range items {
		action, at := evalIdle(c, r.idleStartLocked(c), r.idleMarks[idleKey(c.messageID, c.recipientID)], now, times)
		if action != idleNone {
			at = now
		}
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	r.armIdleAt(next)
}

func (r *Repository) armIdleAt(at time.Time) {
	if r.idleTimer != nil {
		r.idleTimer.Stop()
		r.idleTimer = nil
	}
	if at.IsZero() {
		return
	}
	delay := at.Sub(r.clock.Now())
	if delay < 0 {
		delay = 0
	}
	r.idleTimer = r.replyDeadlineAfter(delay, func() {
		if err := r.ReconcileIdleReminders(context.Background()); err != nil {
			r.reportReplyDeadlineError(err)
		}
	})
}

func (r *Repository) armIdleRetry() { r.armIdleAt(r.clock.Now().Add(time.Second)) }

// onIdleSettingsChanged re-times waiting reminders and notices (I-9).
func (r *Repository) onIdleSettingsChanged() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scheduleIdlePass()
}

package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type deadlineItem struct {
	messageID, recipientID, senderID, text string
	replyBy                                int64
}

// An open deadline is a receipt whose open_reply_by_us is set (room.md R-11);
// it is cleared when the receipt leaves "open", so the set never grows with
// closed deadlines.
const replyDeadlineDueQuery = `SELECT e.message_id,e.member_id,m.sender_member_id,m.content_text,e.open_reply_by_us FROM message_receipts e INDEXED BY message_receipts_open_deadline JOIN messages m ON m.message_id=e.message_id WHERE e.owes_reply=1 AND e.open_reply_by_us IS NOT NULL AND e.open_reply_by_us<=? AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=m.channel_id) ORDER BY e.open_reply_by_us,e.message_id,e.member_id`
const replyDeadlineMinQuery = `SELECT min(open_reply_by_us) FROM message_receipts e WHERE owes_reply=1 AND open_reply_by_us IS NOT NULL AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=e.channel_id)`

func (r *Repository) recordReplyTx(ctx context.Context, tx *sql.Tx, authorID, targetID string, now time.Time) error {
	result, err := tx.ExecContext(ctx, `UPDATE message_receipts SET reply_state='replied',replied_at_us=?,open_reply_by_us=NULL WHERE message_id=? AND member_id=? AND reply_state IS NOT 'replied' AND EXISTS(SELECT 1 FROM members WHERE member_id=? AND status='active') AND EXISTS(SELECT 1 FROM messages WHERE message_id=? AND sender_member_id<>?)`, now.UnixMicro(), targetID, authorID, authorID, targetID, authorID)
	if err != nil {
		return fmt.Errorf("record reply: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	return r.appendReadStateEventTx(ctx, tx, Actor{}, targetID)
}

// ReconcileReplyDeadlines serializes with admission, replies and deletions, but
// commits each recipient independently so a bad recipient cannot block others.
func (r *Repository) ReconcileReplyDeadlines(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return ErrServerStopping
	}
	rows, err := r.store.DB().QueryContext(ctx, replyDeadlineDueQuery, r.now().UnixMicro())
	if err != nil {
		r.armReplyDeadlineRetry()
		return fmt.Errorf("list due reply deadlines: %w", err)
	}
	var items []deadlineItem
	for rows.Next() {
		var v deadlineItem
		if err := rows.Scan(&v.messageID, &v.recipientID, &v.senderID, &v.text, &v.replyBy); err != nil {
			rows.Close()
			r.armReplyDeadlineRetry()
			return err
		}
		items = append(items, v)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		r.armReplyDeadlineRetry()
		return err
	}
	var failures []error
	for _, v := range items {
		err := r.withWrite(ctx, func(tx *sql.Tx) error { return r.fireReplyDeadlineTx(ctx, tx, v) })
		if err != nil {
			r.reportReplyDeadlineError(fmt.Errorf("deadline %s/%s: %w", v.messageID, v.recipientID, err))
			failures = append(failures, err)
		}
	}
	if len(failures) > 0 {
		r.armReplyDeadlineRetry()
		return errors.Join(failures...)
	}
	r.scheduleReplyDeadline()
	return nil
}

func deadlineReason(recipient Member) string {
	if recipient.Membership == MemberDismissed {
		return "removed"
	}
	if recipient.Worker != nil {
		switch recipient.Worker.State {
		case "removed":
			return "removed"
		case "needs_you":
			reason := ""
			if recipient.Worker.Reason != nil {
				reason = *recipient.Worker.Reason
			}
			return "needs attention: " + reason
		case "limited":
			if recipient.Worker.ResumesAt != nil {
				return "limit reached, resumes " + recipient.Worker.ResumesAt.UTC().Format(time.RFC3339)
			}
			return "limit reached"
		case "stopped":
			return "stopped"
		}
	}
	if recipient.Activity != nil && recipient.Activity.LimitHold != nil {
		return "limit reached, resumes " + recipient.Activity.LimitHold.RetryAt.UTC().Format(time.RFC3339)
	}
	if recipient.MailPaused {
		return "messages paused"
	}
	if recipient.Worker != nil {
		switch recipient.Worker.State {
		case "running", "recovering", "starting":
			return ""
		}
	}
	if recipient.Presence != "online" {
		return "offline"
	}
	return ""
}

func (r *Repository) fireReplyDeadlineTx(ctx context.Context, tx *sql.Tx, v deadlineItem) error {
	recipient, err := getMemberTx(ctx, tx, v.recipientID, "")
	if err != nil {
		return err
	}
	if err := r.projectMemberLocked(ctx, tx, &recipient); err != nil {
		return err
	}
	sender, err := getMemberTx(ctx, tx, v.senderID, "")
	if err != nil {
		return err
	}
	senderLabel, err := memberLabel(ctx, tx, sender.ID, sender.DisplayName)
	if err != nil {
		return err
	}
	recipientLabel, err := memberLabel(ctx, tx, recipient.ID, recipient.DisplayName)
	if err != nil {
		return err
	}
	due := fromUnixMicro(v.replyBy).UTC().Format(time.RFC3339)
	target, state := recipient.ID, "reminded"
	prefix := fmt.Sprintf("Reply owed to %s for message %s, due %s: ", senderLabel, v.messageID, due)
	if reason := deadlineReason(recipient); reason != "" {
		target, state = sender.ID, "notified"
		condition := recipientLabel + " is " + reason
		if reason == "removed" {
			condition = recipientLabel + " was removed"
		}
		prefix = fmt.Sprintf("No reply from %s by %s: %s. Message: ", recipientLabel, due, condition)
	}
	if err := r.sendTeamupMailTx(ctx, tx, target, v.messageID, prefix, v.text); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE message_receipts SET reply_state=?,open_reply_by_us=NULL WHERE message_id=? AND member_id=? AND reply_state IS NULL`, state, v.messageID, v.recipientID); err != nil {
		return err
	}
	return r.appendReadStateEventTx(ctx, tx, Actor{}, v.messageID)
}

func (r *Repository) scheduleReplyDeadline() {
	r.scheduleIdlePass()
	if r.replyDeadlineTimer != nil {
		r.replyDeadlineTimer.Stop()
		r.replyDeadlineTimer = nil
	}
	var due sql.NullInt64
	if err := r.store.DB().QueryRow(replyDeadlineMinQuery).Scan(&due); err != nil {
		r.reportReplyDeadlineError(err)
		r.armReplyDeadlineRetry()
		return
	}
	if !due.Valid {
		return
	}
	delay := fromUnixMicro(due.Int64).Sub(r.clock.Now())
	if delay < 0 {
		delay = 0
	}
	r.replyDeadlineTimer = r.replyDeadlineAfter(delay, func() {
		if err := r.ReconcileReplyDeadlines(context.Background()); err != nil {
			r.reportReplyDeadlineError(err)
		}
	})
}
func (r *Repository) armReplyDeadlineRetry() {
	if r.replyDeadlineTimer != nil {
		r.replyDeadlineTimer.Stop()
	}
	r.replyDeadlineTimer = r.replyDeadlineAfter(time.Second, func() {
		if err := r.ReconcileReplyDeadlines(context.Background()); err != nil {
			r.reportReplyDeadlineError(err)
		}
	})
}

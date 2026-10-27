package chat

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type deadlineItem struct {
	messageID, recipientID, senderID, channelID, channelName, text string
	replyBy                                                        int64
	replyState                                                     string
	seen, acknowledged                                             sql.NullInt64
}

const replyDeadlineDueQuery = `SELECT e.message_id,e.recipient_member_id,m.sender_member_id,m.channel_id,c.name,m.content_text,m.reply_by_us,e.reply_state,e.seen_at_us,e.acknowledged_at_us FROM messages m INDEXED BY messages_by_reply_due JOIN mailbox_entries e ON e.message_id=m.message_id JOIN members recipient ON recipient.member_id=e.recipient_member_id AND recipient.kind='agent' JOIN channels c ON c.channel_id=m.channel_id WHERE m.reply_by_us IS NOT NULL AND e.state<>'closed' AND e.recipient_member_id<>m.sender_member_id AND ((e.reply_state IS NULL AND m.reply_by_us<=?) OR (e.reply_state='reminded' AND m.reply_by_us+?<=?)) ORDER BY m.reply_by_us,e.message_id,e.recipient_member_id`

const replyDeadlineMinQuery = `SELECT min(CASE WHEN e.reply_state='reminded' THEN m.reply_by_us+? ELSE m.reply_by_us END) FROM messages m INDEXED BY messages_by_reply_due JOIN mailbox_entries e ON e.message_id=m.message_id JOIN members recipient ON recipient.member_id=e.recipient_member_id AND recipient.kind='agent' WHERE m.reply_by_us IS NOT NULL AND e.state<>'closed' AND e.recipient_member_id<>m.sender_member_id AND coalesce(e.reply_state,'') NOT IN ('replied','notified')`

func (r *Repository) recordReplyTx(ctx context.Context, tx *sql.Tx, authorID, targetID string, now time.Time) error {
	var state, entryState string
	var requested sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT coalesce(e.reply_state,''), e.state, n.notice_id FROM mailbox_entries e JOIN messages m ON m.message_id=e.message_id JOIN members recipient ON recipient.member_id=e.recipient_member_id AND recipient.kind='agent' LEFT JOIN mailbox_notices n ON n.identity_key='reply_requested:'||e.message_id||':'||e.recipient_member_id WHERE e.message_id=? AND e.recipient_member_id=? AND e.state<>'closed' AND m.reply_by_us IS NOT NULL AND m.sender_member_id<>e.recipient_member_id`, targetID, authorID).Scan(&state, &entryState, &requested)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find reply deadline target: %w", err)
	}
	if state == "replied" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mailbox_entries SET reply_state='replied', replied_at_us=? WHERE message_id=? AND recipient_member_id=?`, now.UnixMicro(), targetID, authorID); err != nil {
		return fmt.Errorf("record reply: %w", err)
	}
	if err := r.appendEvent(ctx, tx, Actor{}, "message.read_state.updated", "message", targetID, nil, readStateEventPayload(ReadState{MemberID: authorID, State: entryState, RepliedAt: &now, ReplyState: "replied"})); err != nil {
		return err
	}
	if requested.Valid {
		if _, err := tx.ExecContext(ctx, `UPDATE mailbox_notices SET state='acknowledged', acknowledged_at_us=? WHERE notice_id=? AND state='unread'`, now.UnixMicro(), requested.String); err != nil {
			return fmt.Errorf("retire reply reminder: %w", err)
		}
	}
	r.queueBatchLocked(authorID)
	return nil
}

func (r *Repository) ReconcileReplyDeadlines(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.withWrite(ctx, func(tx *sql.Tx) error { return r.reconcileReplyDeadlinesTx(ctx, tx) }); err != nil {
		return err
	}
	r.scheduleReplyDeadline()
	return nil
}

func (r *Repository) reconcileReplyDeadlinesTx(ctx context.Context, tx *sql.Tx) error {
	now := r.now()
	nowUS := now.UnixMicro()
	graceUS := r.settings.Get().ReplyGraceMS * 1000
	rows, err := tx.QueryContext(ctx, replyDeadlineDueQuery, nowUS, graceUS, nowUS)
	if err != nil {
		return fmt.Errorf("list due reply deadlines: %w", err)
	}
	var items []deadlineItem
	for rows.Next() {
		var v deadlineItem
		var rs sql.NullString
		if err := rows.Scan(&v.messageID, &v.recipientID, &v.senderID, &v.channelID, &v.channelName, &v.text, &v.replyBy, &rs, &v.seen, &v.acknowledged); err != nil {
			rows.Close()
			return err
		}
		v.replyState = rs.String
		items = append(items, v)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, v := range items {
		recipient, err := getMemberTx(ctx, tx, v.recipientID, "")
		if err != nil {
			return err
		}
		if err := r.projectMemberLocked(ctx, tx, &recipient); err != nil {
			return err
		}
		replyBy := fromUnixMicro(v.replyBy).UTC().Format(time.RFC3339Nano)
		excerpt := excerptText(v.text, int(r.settings.Get().ExcerptBytes))
		if v.replyState == "" {
			senderLabel := v.senderID
			if sender, e := getMemberTx(ctx, tx, v.senderID, ""); e == nil {
				senderLabel, e = memberLabel(ctx, tx, sender.ID, sender.DisplayName)
				if e != nil {
					return e
				}
			}
			body := ReplyRequestedNotice{Kind: "reply_requested", MessageID: v.messageID, ChannelID: v.channelID, ChannelName: v.channelName, SenderMemberID: v.senderID, SenderLabel: senderLabel, ReplyBy: replyBy, Excerpt: excerpt, TextBytes: len(v.text)}
			if err := r.createNoticeTx(ctx, tx, v.recipientID, "reply_requested:"+v.messageID+":"+v.recipientID, body, nowUS); err != nil {
				return err
			}
			remindable := recipient.Presence == "online" && !recipient.DeliveryPaused && (recipient.Activity == nil || recipient.Activity.Status != "unavailable")
			if remindable && r.settings.Get().ReplyGraceMS > 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE mailbox_entries SET reply_state='reminded' WHERE message_id=? AND recipient_member_id=? AND reply_state IS NULL`, v.messageID, v.recipientID); err != nil {
					return err
				}
				continue
			}
			if err := r.createReplyOverdueTx(ctx, tx, v, recipient, remindable, replyBy, excerpt, nowUS); err != nil {
				return err
			}
		} else if err := r.createReplyOverdueTx(ctx, tx, v, recipient, true, replyBy, excerpt, nowUS); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) createReplyOverdueTx(ctx context.Context, tx *sql.Tx, v deadlineItem, recipient Member, reminded bool, replyBy, excerpt string, nowUS int64) error {
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM members WHERE member_id=? AND kind='agent' AND status='active'`, v.senderID).Scan(&active); err != nil {
		return err
	}
	if active == 0 {
		_, err := tx.ExecContext(ctx, `UPDATE mailbox_entries SET reply_state='notified' WHERE message_id=? AND recipient_member_id=? AND reply_state IS NOT 'replied'`, v.messageID, v.recipientID)
		return err
	}
	label, err := memberLabel(ctx, tx, recipient.ID, recipient.DisplayName)
	if err != nil {
		return err
	}
	read := "unread"
	if v.seen.Valid || v.acknowledged.Valid {
		read = "read"
	}
	status := "unknown"
	var reason *Reason
	var observed *string
	if recipient.Activity != nil && !recipient.Activity.Historical {
		status = recipient.Activity.Status
		if status == "" {
			status = "unknown"
		}
		reason = recipient.Activity.Reason
		if recipient.Activity.ObservedAt != nil {
			s := recipient.Activity.ObservedAt.UTC().Format(time.RFC3339Nano)
			observed = &s
		}
	}
	body := ReplyOverdueNotice{Kind: "reply_overdue", MessageID: v.messageID, ChannelID: v.channelID, ChannelName: v.channelName, RecipientMemberID: v.recipientID, RecipientLabel: label, ReplyBy: replyBy, Excerpt: excerpt, TextBytes: len(v.text), Reminded: reminded, ReadState: read, Presence: recipient.Presence, Paused: recipient.DeliveryPaused, ActivityStatus: status, ActivityReason: reason, ActivityObservedAt: observed}
	if err := r.createNoticeTx(ctx, tx, v.senderID, "reply_overdue:"+v.messageID+":"+v.recipientID, body, nowUS); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE mailbox_entries SET reply_state='notified' WHERE message_id=? AND recipient_member_id=? AND reply_state IS NOT 'replied'`, v.messageID, v.recipientID)
	return err
}

func (r *Repository) scheduleReplyDeadline() {
	if r.replyDeadlineTimer != nil {
		r.replyDeadlineTimer.Stop()
		r.replyDeadlineTimer = nil
	}
	var due sql.NullInt64
	grace := r.settings.Get().ReplyGraceMS * 1000
	err := r.store.DB().QueryRow(replyDeadlineMinQuery, grace).Scan(&due)
	if err != nil {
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
			r.mu.Lock()
			r.armReplyDeadlineRetry()
			r.mu.Unlock()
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
			r.mu.Lock()
			r.armReplyDeadlineRetry()
			r.mu.Unlock()
		}
	})
}

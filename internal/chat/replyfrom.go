package chat

import (
	"context"
	"database/sql"
	"regexp"
	"slices"
	"time"
)

// replyFrom implements admission check 13a, after the deadline itself is valid.
func replyFrom(request SendMessageRequest, senderID string, recipients []string, deadline bool) (map[string]bool, error) {
	owing := make(map[string]bool)
	refuse := func(reason string) (map[string]bool, error) { return nil, &ReplyDeadlineError{Reason: reason} }
	if request.ReplyFromMemberIDs != nil && !deadline {
		return refuse("reply_from_without_deadline")
	}
	if !deadline {
		return owing, nil
	}
	for _, id := range request.ReplyFromMemberIDs {
		if id == senderID || !slices.Contains(recipients, id) {
			return refuse("reply_from_not_recipient")
		}
		owing[id] = true
	}
	var eligible []string
	for _, id := range recipients {
		if id != senderID {
			eligible = append(eligible, id)
		}
	}
	if len(eligible) == 0 {
		return refuse("reply_from_no_recipient")
	}
	if request.QuestionBatch != nil {
		answerer := request.QuestionBatch.AnswererMemberID
		if request.ReplyFromMemberIDs != nil && (len(owing) != 1 || !owing[answerer]) {
			return refuse("reply_from_not_answerer")
		}
		owing[answerer] = true
	} else if request.ReplyFromMemberIDs == nil {
		if len(eligible) > 1 {
			return refuse("reply_from_required")
		}
		owing[eligible[0]] = true
	}
	return owing, nil
}

var citedMessageID = regexp.MustCompile(`msg_[0-9a-z]{26}`)

// Admission considers the first 20 distinct cited IDs, in textual order. The
// bounded message text limits scanning; repeated citations do not consume slots.
// The caller holds r.mu and the admission transaction, just like threaded replies.
func (r *Repository) recordCitedRepliesTx(ctx context.Context, tx *sql.Tx, authorID, text string, recipients []string, now time.Time) error {
	seen := make(map[string]bool)
	for len(seen) < 20 {
		match := citedMessageID.FindStringIndex(text)
		if match == nil {
			break
		}
		id := text[match[0]:match[1]]
		text = text[match[1]:]
		if seen[id] {
			continue
		}
		seen[id] = true
		var sender string
		err := tx.QueryRowContext(ctx, `SELECT m.sender_member_id FROM messages m JOIN message_receipts e ON e.message_id=m.message_id WHERE m.message_id=? AND e.member_id=? AND e.owes_reply=1 AND e.reply_state IS NOT 'replied' AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=m.channel_id)`, id, authorID).Scan(&sender)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		if slices.Contains(recipients, sender) {
			if err := r.recordReplyTx(ctx, tx, authorID, id, now); err != nil {
				return err
			}
		}
	}
	return nil
}

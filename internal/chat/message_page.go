package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// A page of messages reads what each message carries (recipients, attachments,
// receipts, reactions, question batches and their answers, bookmarks, mentions) with one
// statement per kind for the whole page, so the cost doesn't depend on how many
// messages it holds. The message IDs travel as one JSON array
// argument, so every statement's text is the same for every page size.
const pageIDs = `(SELECT value FROM json_each(?))`

func pageIDsArgument(messages []Message) (string, error) {
	ids := make([]string, len(messages))
	for i := range messages {
		ids[i] = messages[i].ID
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// loadMessagesByID reads the envelopes of the given messages, in the given
// order, then their lookups (enrichMessagePage). A missing message is
// ErrNotFound, as for a single read.
func loadMessagesByID(ctx context.Context, database queryer, viewer string, ids []string, afterEnvelope ...func()) ([]Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := database.QueryContext(ctx, messageSelect+" WHERE m.message_id IN "+pageIDs, string(raw))
	if err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	byID := make(map[string]Message, len(ids))
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		byID[message.ID] = message
	}
	if err := closeRows(rows, "messages"); err != nil {
		return nil, err
	}
	messages := make([]Message, 0, len(ids))
	for _, id := range ids {
		message, ok := byID[id]
		if !ok {
			return nil, ErrNotFound
		}
		messages = append(messages, message)
	}
	for _, hook := range afterEnvelope {
		if hook != nil {
			hook()
		}
	}
	if err := enrichMessagePage(ctx, database, viewer, messages); err != nil {
		return nil, err
	}
	return messages, nil
}

// enrichMessagePage fills the lookups of every message on the page with
// a fixed number of statements.
func enrichMessagePage(ctx context.Context, database queryer, viewer string, messages []Message) error {
	if len(messages) == 0 {
		return nil
	}
	ids, err := pageIDsArgument(messages)
	if err != nil {
		return err
	}
	byID := make(map[string]*Message, len(messages))
	for i := range messages {
		byID[messages[i].ID] = &messages[i]
		messages[i].Attachments = []Attachment{}
		messages[i].Mentions = []Mention{}
		messages[i].Reactions = MessageReactions{Items: []ReactionSummary{}}
	}
	if err := loadPageRecipients(ctx, database, ids, byID); err != nil {
		return err
	}
	if err := loadPageAttachments(ctx, database, ids, byID); err != nil {
		return err
	}
	if err := loadPageReadStates(ctx, database, ids, byID); err != nil {
		return err
	}
	if err := loadPageReactions(ctx, database, viewer, ids, byID); err != nil {
		return err
	}
	if err := loadPageQuestionBatches(ctx, database, ids, byID); err != nil {
		return err
	}
	if err := loadPageBookmarks(ctx, database, viewer, ids, byID); err != nil {
		return err
	}
	return loadPageMentions(ctx, database, ids, byID)
}

func loadPageRecipients(ctx context.Context, database queryer, ids string, byID map[string]*Message) error {
	rows, err := database.QueryContext(ctx, `SELECT message_id, recipient_member_id FROM message_recipients
WHERE message_id IN `+pageIDs+` ORDER BY message_id, recipient_member_id`, ids)
	if err != nil {
		return fmt.Errorf("load message recipients: %w", err)
	}
	for rows.Next() {
		var id, recipient string
		if err := rows.Scan(&id, &recipient); err != nil {
			rows.Close()
			return fmt.Errorf("scan message recipient: %w", err)
		}
		byID[id].RecipientIDs = append(byID[id].RecipientIDs, recipient)
	}
	return closeRows(rows, "message recipients")
}

func loadPageAttachments(ctx context.Context, database queryer, ids string, byID map[string]*Message) error {
	rows, err := database.QueryContext(ctx, `SELECT message_id, attachment_id, file_name, media_type, size_bytes, sha256, removed_at_us IS NOT NULL
FROM message_attachments WHERE message_id IN `+pageIDs+` ORDER BY message_id, position`, ids)
	if err != nil {
		return fmt.Errorf("load message attachments: %w", err)
	}
	for rows.Next() {
		var id string
		var item Attachment
		var digest []byte
		if err := rows.Scan(&id, &item.ID, &item.FileName, &item.MediaType, &item.SizeBytes, &digest, &item.Removed); err != nil {
			rows.Close()
			return fmt.Errorf("scan message attachment: %w", err)
		}
		copy(item.SHA256[:], digest)
		byID[id].Attachments = append(byID[id].Attachments, item)
	}
	return closeRows(rows, "message attachments")
}

func loadPageReadStates(ctx context.Context, database queryer, ids string, byID map[string]*Message) error {
	rows, err := database.QueryContext(ctx, `SELECT message_id, member_id, seen_at_us, reply_state, replied_at_us, owes_reply
FROM message_receipts WHERE message_id IN `+pageIDs+` ORDER BY message_id, member_id`, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var state ReadState
		var seen, replied sql.NullInt64
		var reply sql.NullString
		if err := rows.Scan(&id, &state.MemberID, &seen, &reply, &replied, &state.OwesReply); err != nil {
			rows.Close()
			return err
		}
		state.SeenAt = optionalMicro(seen)
		state.RepliedAt = optionalMicro(replied)
		state.ReplyState = reply.String
		byID[id].ReadState = append(byID[id].ReadState, state)
	}
	return closeRows(rows, "message receipts")
}

// loadPageReactions reads every message's summary page (the first
// defaultHistoryLimit emoji by first reaction, at most reactionSummaryMembers
// reactors each) in one statement, as loadMessageReactions does per message.
func loadPageReactions(ctx context.Context, database queryer, viewer, ids string, byID map[string]*Message) error {
	rows, err := database.QueryContext(ctx, `WITH summaries AS (
 SELECT message_id, emoji, min(created_at_us) first_at, count(*) n, max(member_id = ?) mine
 FROM message_reactions WHERE message_id IN `+pageIDs+` GROUP BY message_id, emoji
), ranked AS (
 SELECT *, row_number() OVER (PARTITION BY message_id ORDER BY first_at, emoji) rn, count(*) OVER (PARTITION BY message_id) total FROM summaries
)
SELECT s.message_id, s.sequence, r.emoji, r.first_at, r.n, r.mine, r.rn, r.total,
(SELECT json_group_array(member_id) FROM (SELECT member_id FROM message_reactions WHERE message_id = s.message_id AND emoji = r.emoji ORDER BY created_at_us, member_id LIMIT `+fmt.Sprint(reactionSummaryMembers)+`))
FROM message_reaction_state s LEFT JOIN ranked r ON r.message_id = s.message_id AND r.rn <= `+fmt.Sprint(defaultHistoryLimit)+`
WHERE s.message_id IN `+pageIDs+` ORDER BY s.message_id, r.rn`, viewer, ids, ids)
	if err != nil {
		return fmt.Errorf("load message reactions: %w", err)
	}
	for rows.Next() {
		var id string
		var members sql.NullString
		var sequence int64
		var emoji sql.NullString
		var first, count, mine, rank, total sql.NullInt64
		if err := rows.Scan(&id, &sequence, &emoji, &first, &count, &mine, &rank, &total, &members); err != nil {
			rows.Close()
			return err
		}
		if sequence == 0 {
			continue // no reaction state yet: an empty summary, as for a single message
		}
		reactions := &byID[id].Reactions
		reactions.Sequence = sequence
		if !emoji.Valid {
			continue
		}
		summary := ReactionSummary{Emoji: emoji.String, Count: count.Int64, ReactedByCaller: viewer != "" && mine.Int64 == 1, MemberIDs: []string{}}
		if err := json.Unmarshal([]byte(members.String), &summary.MemberIDs); err != nil {
			rows.Close()
			return err
		}
		summary.MoreMembers = summary.Count - int64(len(summary.MemberIDs))
		reactions.Items = append(reactions.Items, summary)
		if rank.Int64 == defaultHistoryLimit && total.Int64 > defaultHistoryLimit {
			reactions.MoreEmoji = total.Int64 - defaultHistoryLimit
			reactions.NextCursor = encodeReactionCursor(reactionCursor{MessageID: id, Sequence: sequence, At: first.Int64, Key: emoji.String})
		}
	}
	return closeRows(rows, "message reactions")
}

func loadPageQuestionBatches(ctx context.Context, database queryer, ids string, byID map[string]*Message) error {
	rows, err := database.QueryContext(ctx, `SELECT message_id, answerer_member_id, state, questions_json, answers_json,
created_sequence, closed_sequence, closed_by_member_id, closed_at_us, reply_status, reply_message_id
FROM question_batches WHERE message_id IN `+pageIDs+`
OR (reply_message_id IS NOT NULL AND reply_message_id IN `+pageIDs+`)`, ids, ids)
	if err != nil {
		return fmt.Errorf("read question batch: %w", err)
	}
	for rows.Next() {
		var id, questions string
		var batch QuestionBatchState
		var answers, closedBy, replyStatus, replyID sql.NullString
		var closedSequence, closedAt sql.NullInt64
		if err := rows.Scan(&id, &batch.AnswererMemberID, &batch.State, &questions, &answers, &batch.CreatedSequence,
			&closedSequence, &closedBy, &closedAt, &replyStatus, &replyID); err != nil {
			rows.Close()
			return fmt.Errorf("read question batch: %w", err)
		}
		if err := json.Unmarshal([]byte(questions), &batch.Questions); err != nil {
			rows.Close()
			return fmt.Errorf("%w: stored questions: %v", ErrInvariant, err)
		}
		if answers.Valid {
			if err := json.Unmarshal([]byte(answers.String), &batch.Answers); err != nil {
				rows.Close()
				return fmt.Errorf("%w: stored answers: %v", ErrInvariant, err)
			}
		}
		batch.Sequence = batch.CreatedSequence
		if closedSequence.Valid {
			batch.Sequence = closedSequence.Int64
		}
		batch.ClosedAt = optionalMicro(closedAt)
		batch.ClosedByMemberID, batch.ReplyStatus, batch.ReplyMessageID = closedBy.String, replyStatus.String, replyID.String
		if message := byID[id]; message != nil {
			message.QuestionBatch = &batch
		}
		if reply := byID[batch.ReplyMessageID]; reply != nil {
			reply.QuestionBatchAnswer = &QuestionBatchAnswer{
				SourceMessageID: id, Questions: batch.Questions,
				Answers: batch.Answers, ClosedByMemberID: batch.ClosedByMemberID,
			}
		}
	}
	return closeRows(rows, "question batches")
}

func loadPageMentions(ctx context.Context, database queryer, ids string, byID map[string]*Message) error {
	rows, err := database.QueryContext(ctx, `SELECT mm.message_id, mm.start, mm.length, mm.kind, mm.target_id, mm.source,
m.display_name, m.status, c.name, c.status
FROM message_mentions mm
LEFT JOIN members m ON mm.kind = 'member' AND m.member_id = mm.target_id
LEFT JOIN channels c ON mm.kind = 'channel' AND c.channel_id = mm.target_id AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=c.channel_id)
WHERE mm.message_id IN `+pageIDs+` ORDER BY mm.message_id, mm.position`, ids)
	if err != nil {
		return fmt.Errorf("load message mentions: %w", err)
	}
	for rows.Next() {
		var id string
		var mention Mention
		var memberName, memberStatus, channelName, channelStatus sql.NullString
		if err := rows.Scan(&id, &mention.Start, &mention.Length, &mention.Kind, &mention.TargetID, &mention.Source,
			&memberName, &memberStatus, &channelName, &channelStatus); err != nil {
			rows.Close()
			return fmt.Errorf("scan message mention: %w", err)
		}
		switch {
		case mention.Kind == "member" && memberName.Valid:
			name := memberName.String
			mention.Name, mention.State = &name, memberStatus.String
		case mention.Kind == "member":
			rows.Close()
			return fmt.Errorf("%w: mention of unknown member %s", ErrInvariant, mention.TargetID)
		case channelName.Valid:
			name := channelName.String
			mention.Name, mention.State = &name, channelStatus.String
		default:
			mention.State = "deleted"
		}
		byID[id].Mentions = append(byID[id].Mentions, mention)
	}
	return closeRows(rows, "message mentions")
}

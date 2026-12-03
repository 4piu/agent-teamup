package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The per-message loaders AT-468 replaced with page loaders (message_page.go),
// kept here as the reference the page loaders must match byte for byte.

func legacyLoadMessage(ctx context.Context, database queryer, viewer, messageID string, afterEnvelope ...func()) (Message, error) {
	message, err := scanMessage(database.QueryRowContext(ctx, messageSelect+" WHERE m.message_id = ?", messageID))
	if errors.Is(err, sql.ErrNoRows) || errors.Is(errors.Unwrap(err), sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	for _, hook := range afterEnvelope {
		if hook != nil {
			hook()
		}
	}
	if message.RecipientIDs, err = loadMessageRecipients(ctx, database, messageID); err != nil {
		return Message{}, err
	}
	if message.Attachments, err = loadMessageAttachments(ctx, database, messageID); err != nil {
		return Message{}, err
	}
	if message.ReadState, err = loadReadState(ctx, database, messageID); err != nil {
		return Message{}, err
	}
	if message.Reactions, err = loadMessageReactions(ctx, database, messageID, viewer); err != nil {
		return Message{}, err
	}
	if message.QuestionBatch, err = loadMessageQuestionBatch(ctx, database, messageID); err != nil {
		return Message{}, err
	}
	message.Mentions, err = loadMessageMentions(ctx, database, messageID)
	return message, err
}

func loadMessageRecipients(ctx context.Context, database queryer, messageID string) ([]string, error) {
	rows, err := database.QueryContext(ctx, `SELECT recipient_member_id
FROM message_recipients WHERE message_id = ? ORDER BY recipient_member_id`, messageID)
	if err != nil {
		return nil, fmt.Errorf("load message recipients: %w", err)
	}
	defer rows.Close()
	var recipients []string
	for rows.Next() {
		var recipient string
		if err := rows.Scan(&recipient); err != nil {
			return nil, fmt.Errorf("scan message recipient: %w", err)
		}
		recipients = append(recipients, recipient)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load message recipients: %w", err)
	}
	return recipients, nil
}

func loadReadState(ctx context.Context, db queryer, messageID string) ([]ReadState, error) {
	rows, err := db.QueryContext(ctx, `SELECT member_id,seen_at_us,reply_state,replied_at_us,owes_reply FROM message_receipts WHERE message_id=? ORDER BY member_id`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var states []ReadState
	for rows.Next() {
		var state ReadState
		var seen, replied sql.NullInt64
		var reply sql.NullString
		if err := rows.Scan(&state.MemberID, &seen, &reply, &replied, &state.OwesReply); err != nil {
			return nil, err
		}
		state.SeenAt = optionalMicro(seen)
		state.RepliedAt = optionalMicro(replied)
		state.ReplyState = reply.String
		states = append(states, state)
	}
	return states, rows.Err()
}

// loadMessageReactions is the summary every message read carries: the first
// page of emoji summaries, how many emoji remain, and the cursor to them.
func loadMessageReactions(ctx context.Context, database queryer, messageID, viewer string) (MessageReactions, error) {
	sequence, err := reactionSequenceTx(ctx, database, messageID)
	if err != nil || sequence == 0 {
		return MessageReactions{Items: []ReactionSummary{}}, err
	}
	filter := ReactionFilter{MessageID: messageID, Limit: defaultHistoryLimit, Viewer: EventViewer{MemberID: viewer}}
	page, err := reactionSummaryPageTx(ctx, database, filter, sequence, nil)
	if err != nil {
		return MessageReactions{}, err
	}
	reactions := MessageReactions{Sequence: sequence, Items: page.Items, NextCursor: page.NextCursor}
	if page.NextCursor != "" {
		var total int64
		if err := database.QueryRowContext(ctx, `SELECT count(DISTINCT emoji) FROM message_reactions WHERE message_id = ?`,
			messageID).Scan(&total); err != nil {
			return MessageReactions{}, fmt.Errorf("count reaction emoji: %w", err)
		}
		reactions.MoreEmoji = total - int64(len(page.Items))
	}
	return reactions, nil
}

func loadMessageQuestionBatch(ctx context.Context, database queryer, messageID string) (*QuestionBatchState, error) {
	batch, found, err := loadOptionalQuestionBatch(ctx, database, messageID)
	if err != nil || !found {
		return nil, err
	}
	return &batch, nil
}

// loadMessageMentions reads a message's annotations with each target's
// current name and state. A channel deleted since is kept and read as
// deleted, with no name.
func loadMessageMentions(ctx context.Context, database queryer, messageID string) ([]Mention, error) {
	rows, err := database.QueryContext(ctx, `SELECT mm.start, mm.length, mm.kind, mm.target_id, mm.source,
m.display_name, m.status, c.name, c.status
FROM message_mentions mm
LEFT JOIN members m ON mm.kind = 'member' AND m.member_id = mm.target_id
LEFT JOIN channels c ON mm.kind = 'channel' AND c.channel_id = mm.target_id AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=c.channel_id)
WHERE mm.message_id = ? ORDER BY mm.position`, messageID)
	if err != nil {
		return nil, fmt.Errorf("load message mentions: %w", err)
	}
	defer rows.Close()
	mentions := []Mention{}
	for rows.Next() {
		var mention Mention
		var memberName, memberStatus, channelName, channelStatus sql.NullString
		if err := rows.Scan(&mention.Start, &mention.Length, &mention.Kind, &mention.TargetID, &mention.Source,
			&memberName, &memberStatus, &channelName, &channelStatus); err != nil {
			return nil, fmt.Errorf("scan message mention: %w", err)
		}
		switch {
		case mention.Kind == "member" && memberName.Valid:
			name := memberName.String
			mention.Name, mention.State = &name, memberStatus.String
		case mention.Kind == "member":
			return nil, fmt.Errorf("%w: mention of unknown member %s", ErrInvariant, mention.TargetID)
		case channelName.Valid:
			name := channelName.String
			mention.Name, mention.State = &name, channelStatus.String
		default:
			mention.State = "deleted"
		}
		mentions = append(mentions, mention)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load message mentions: %w", err)
	}
	return mentions, nil
}

// legacyProjectWorker is the per-member worker projection the batched
// projectWorkers replaced.
func legacyProjectWorker(ctx context.Context, database queryer, memberID string, now time.Time) (*Worker, error) {
	var worker Worker
	var data []byte
	var reported int64
	err := database.QueryRowContext(ctx, `SELECT adapter,host_id,state,sub_state,reason,detail_json,reported_at_us FROM worker_reports WHERE member_id=?`, memberID).
		Scan(&worker.Adapter, &worker.HostID, &worker.State, &worker.SubState, &worker.Reason, &data, &reported)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("project worker report: %w", err)
	}
	var detail workerReportDetail
	if err := json.Unmarshal(data, &detail); err != nil {
		return nil, fmt.Errorf("decode worker report: %w", err)
	}
	worker.Model, worker.Effort, worker.Limits, worker.ResumesAt = detail.Model, detail.Effort, detail.Limits, detail.ResumesAt
	if worker.Limits == nil {
		worker.Limits = []RuntimeLimitWindow{}
	}
	for i := range worker.Limits {
		worker.Limits[i].Historical = now.Sub(worker.Limits[i].ObservedAt) > 15*time.Minute
	}
	worker.Context = detail.Context
	worker.backgroundTasks = detail.BackgroundTasks
	worker.Autocompact = detail.Autocompact
	worker.ReportedAt = time.UnixMicro(reported).UTC()
	return &worker, nil
}

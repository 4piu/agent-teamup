package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/storage"
)

type MemberMessageFilter struct {
	Viewer         EventViewer
	MemberID       string
	AfterSequence  int64
	BeforeSequence *int64
	Limit          int
	Newest         bool
}

type MessagePrioritySummary struct {
	Count        int64      `json:"count"`
	OldestSentAt *time.Time `json:"oldest_sent_at"`
}

type MemberMessageSummary struct {
	ThroughSequence int64                  `json:"through_sequence"`
	Count           int64                  `json:"count"`
	Urgent          MessagePrioritySummary `json:"urgent"`
	Normal          MessagePrioritySummary `json:"normal"`
	Low             MessagePrioritySummary `json:"low"`
}

// The recipient index is the driving side. Receipt and record tables never
// participate in this selection; enrichment starts only after the page is fixed.
const memberMessageFrom = ` FROM message_recipients mr INDEXED BY message_recipients_member_sequence
JOIN messages m ON m.message_id=mr.message_id
WHERE mr.recipient_member_id=? AND mr.accepted_sequence>? AND m.sender_member_id<>?
AND EXISTS(SELECT 1 FROM channels c WHERE c.channel_id=m.channel_id AND c.status='active')`

func validateMemberMessageCursor(memberID string, after int64) error {
	if identity.Validate(memberID, "mem") != nil || after < 0 {
		return fmt.Errorf("%w: invalid member or message cursor", ErrInvalidRequest)
	}
	return nil
}

func (r *Repository) ListMemberMessages(ctx context.Context, filter MemberMessageFilter) (MessagePage, error) {
	if err := validateMemberMessageCursor(filter.MemberID, filter.AfterSequence); err != nil {
		return MessagePage{}, err
	}
	if filter.BeforeSequence != nil && *filter.BeforeSequence < 0 {
		return MessagePage{}, fmt.Errorf("%w: invalid upper message cursor", ErrInvalidRequest)
	}
	if filter.Limit == 0 {
		filter.Limit = defaultHistoryLimit
	}
	if filter.Limit < 1 || filter.Limit > maxHistoryLimit {
		return MessagePage{}, fmt.Errorf("%w: limit must be between 1 and 100", ErrInvalidRequest)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return MessagePage{}, err
	}
	defer tx.Rollback()
	// Select envelopes through the same column/scanner contract as history.
	columns := strings.SplitN(messageSelect, "\nFROM messages m", 2)[0]
	from := strings.Replace(memberMessageFrom, "WHERE mr.recipient_member_id", "LEFT JOIN message_bridge_sources s ON s.message_id=m.message_id\nWHERE mr.recipient_member_id", 1)
	predicate, visibilityArgs := readableChannelSQL("vc", filter.Viewer)
	from += " AND EXISTS(SELECT 1 FROM channels vc WHERE vc.channel_id=m.channel_id AND " + predicate + ")"
	args := append([]any{filter.MemberID, filter.AfterSequence, filter.MemberID}, visibilityArgs...)
	if filter.BeforeSequence != nil {
		from += " AND mr.accepted_sequence<?"
		args = append(args, *filter.BeforeSequence)
	}
	direction := "ASC"
	if filter.Newest {
		direction = "DESC"
	}
	rows, err := tx.QueryContext(ctx, columns+from+" ORDER BY mr.accepted_sequence "+direction+" LIMIT ?", append(args, filter.Limit+1)...)
	if err != nil {
		return MessagePage{}, fmt.Errorf("select member messages: %w", err)
	}
	messages := []Message{}
	for rows.Next() {
		message, e := scanMessage(rows)
		if e != nil {
			rows.Close()
			return MessagePage{}, e
		}
		messages = append(messages, message)
	}
	if err = closeRows(rows, "member messages"); err != nil {
		return MessagePage{}, err
	}
	page := MessagePage{Messages: messages, NextAfterSequence: filter.AfterSequence, HasMore: len(messages) > filter.Limit}
	if page.HasMore {
		page.Messages = page.Messages[:filter.Limit]
	}
	if err = enrichMemberMessages(ctx, tx, filter.MemberID, page.Messages); err != nil {
		return MessagePage{}, err
	}
	if len(page.Messages) > 0 {
		page.NextAfterSequence = page.Messages[len(page.Messages)-1].AcceptedSequence
	}
	return page, tx.Commit()
}

func (r *Repository) SummarizeMemberMessages(ctx context.Context, memberID string, after int64) (MemberMessageSummary, error) {
	if err := validateMemberMessageCursor(memberID, after); err != nil {
		return MemberMessageSummary{}, err
	}
	summary := MemberMessageSummary{ThroughSequence: after}
	predicate, args := readableChannelSQL("vc", EventViewer{MemberID: memberID, Kind: ViewerAgent})
	args = append([]any{memberID, after, memberID}, args...)
	rows, err := r.store.DB().QueryContext(ctx, `SELECT m.priority,count(*),min(m.created_at_us),max(mr.accepted_sequence)`+memberMessageFrom+` AND EXISTS(SELECT 1 FROM channels vc WHERE vc.channel_id=m.channel_id AND `+predicate+`) GROUP BY m.priority`, args...)
	if err != nil {
		return summary, fmt.Errorf("summarize member messages: %w", err)
	}
	for rows.Next() {
		var priority string
		var count, oldest, through int64
		if err = rows.Scan(&priority, &count, &oldest, &through); err != nil {
			rows.Close()
			return summary, err
		}
		var target *MessagePrioritySummary
		switch priority {
		case "urgent":
			target = &summary.Urgent
		case "normal":
			target = &summary.Normal
		case "low":
			target = &summary.Low
		default:
			rows.Close()
			return summary, fmt.Errorf("%w: unknown stored priority", ErrInvariant)
		}
		at := fromUnixMicro(oldest)
		target.Count = count
		target.OldestSentAt = &at
		summary.Count += count
		if through > summary.ThroughSequence {
			summary.ThroughSequence = through
		}
	}
	return summary, closeRows(rows, "member summary")
}

type InstructionChange struct {
	Source    string `json:"source"`
	ChannelID string `json:"channel_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Revision  int64  `json:"revision"`
}

type InstructionChanges struct {
	ThroughSequence int64               `json:"through_sequence"`
	Changed         []InstructionChange `json:"changed"`
}

// InstructionChangesAfter answers which instructions the member has not
// landed (room.md R-9). ThroughSequence is the watermark the answer read
// through, whether or not anything changed. A cursor below the event floor
// lists every current instruction the member can read, since the events that
// would say what changed are gone.
func (r *Repository) InstructionChangesAfter(ctx context.Context, memberID string, after int64) (InstructionChanges, error) {
	result := InstructionChanges{ThroughSequence: after, Changed: []InstructionChange{}}
	if err := validateMemberMessageCursor(memberID, after); err != nil {
		return result, err
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, fmt.Errorf("begin instruction changes: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	watermark, err := storage.ProjectSequenceWatermark(ctx, tx)
	if err != nil {
		return result, err
	}
	floor, err := storage.ProjectSequenceFloor(ctx, tx)
	if err != nil {
		return result, err
	}
	if watermark > result.ThroughSequence {
		result.ThroughSequence = watermark
	}
	predicate, visibilityArgs := readableChannelSQL("c", EventViewer{MemberID: memberID, Kind: ViewerAgent})
	readable := `c.status='active' AND (c.is_global=1 OR EXISTS(
SELECT 1 FROM channel_cohort_members cm WHERE cm.channel_id=c.channel_id AND cm.member_id=?)) AND ` + predicate
	var rows *sql.Rows
	if after < floor {
		rows, err = tx.QueryContext(ctx, `SELECT 'room.instructions.updated','',ri.revision,'' FROM room_instructions ri
UNION ALL
SELECT * FROM (SELECT 'channel.instructions.updated',c.channel_id,ci.revision,c.name FROM channel_instructions ci JOIN channels c ON c.channel_id=ci.channel_id
WHERE `+readable+` ORDER BY ci.updated_at_us,c.channel_id)`, append([]any{memberID}, visibilityArgs...)...)
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT e.event_type,e.affected_entity_id,
CASE WHEN e.event_type='room.instructions.updated' THEN coalesce(ri.revision,0) ELSE coalesce(ci.revision,0) END,coalesce(c.name,'')
FROM durable_events e
LEFT JOIN room_instructions ri ON e.event_type='room.instructions.updated' AND ri.singleton=1
LEFT JOIN channels c ON e.event_type='channel.instructions.updated' AND c.channel_id=e.affected_entity_id
LEFT JOIN channel_instructions ci ON ci.channel_id=c.channel_id
WHERE e.sequence>? AND e.sequence<=? AND (e.event_type='room.instructions.updated' OR
(e.event_type='channel.instructions.updated' AND `+readable+`))
GROUP BY e.event_type,e.affected_entity_id ORDER BY max(e.sequence)`, append([]any{after, watermark, memberID}, visibilityArgs...)...)
	}
	if err != nil {
		return result, fmt.Errorf("read instruction changes: %w", err)
	}
	for rows.Next() {
		var kind, id, name string
		var revision int64
		if err = rows.Scan(&kind, &id, &revision, &name); err != nil {
			rows.Close()
			return result, err
		}
		item := InstructionChange{Source: "room", Revision: revision}
		if kind == "channel.instructions.updated" {
			item.Source = "channel"
			item.ChannelID = id
			item.Name = name
		}
		result.Changed = append(result.Changed, item)
	}
	if err = closeRows(rows, "instruction changes"); err != nil {
		return result, err
	}
	return result, tx.Commit()
}

func memberPageIDs(messages []Message) (string, []any, map[string]*Message) {
	args := make([]any, 0, len(messages))
	byID := make(map[string]*Message, len(messages))
	for i := range messages {
		args = append(args, messages[i].ID)
		byID[messages[i].ID] = &messages[i]
		messages[i].Attachments = []Attachment{}
		messages[i].Mentions = []Mention{}
		messages[i].Reactions = MessageReactions{Items: []ReactionSummary{}}
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(messages)), ","), args, byID
}

// Six page-batched loads follow the six loadMessage enrichers. No loader can
// remove or reorder an envelope, nor does the summary call any of them.
func enrichMemberMessages(ctx context.Context, db queryer, viewer string, messages []Message) error {
	if len(messages) == 0 {
		return nil
	}
	in, args, byID := memberPageIDs(messages)
	loaders := []func(context.Context, queryer, string, []any, map[string]*Message) error{
		loadMemberRecipients, loadMemberAttachments, loadMemberReadStates,
		func(ctx context.Context, db queryer, in string, args []any, byID map[string]*Message) error {
			return loadMemberReactions(ctx, db, in, args, byID, viewer)
		},
		loadMemberQuestionBatches, loadMemberMentions,
	}
	for _, load := range loaders {
		if err := load(ctx, db, in, args, byID); err != nil {
			return err
		}
	}
	return nil
}

func loadMemberRecipients(ctx context.Context, db queryer, in string, args []any, byID map[string]*Message) error {
	rows, err := db.QueryContext(ctx, `SELECT message_id,recipient_member_id FROM message_recipients WHERE message_id IN (`+in+`) ORDER BY message_id,recipient_member_id`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, recipient string
		if err = rows.Scan(&id, &recipient); err != nil {
			rows.Close()
			return err
		}
		byID[id].RecipientIDs = append(byID[id].RecipientIDs, recipient)
	}
	return closeRows(rows, "page recipients")
}

func loadMemberAttachments(ctx context.Context, db queryer, in string, args []any, byID map[string]*Message) error {
	rows, err := db.QueryContext(ctx, `SELECT message_id,attachment_id,file_name,media_type,size_bytes,sha256,removed_at_us IS NOT NULL FROM message_attachments WHERE message_id IN (`+in+`) ORDER BY message_id,position`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var item Attachment
		var digest []byte
		if err = rows.Scan(&id, &item.ID, &item.FileName, &item.MediaType, &item.SizeBytes, &digest, &item.Removed); err != nil {
			rows.Close()
			return err
		}
		copy(item.SHA256[:], digest)
		byID[id].Attachments = append(byID[id].Attachments, item)
	}
	return closeRows(rows, "page attachments")
}

func loadMemberReadStates(ctx context.Context, db queryer, in string, args []any, byID map[string]*Message) error {
	rows, err := db.QueryContext(ctx, `SELECT message_id,member_id,seen_at_us,replied_at_us,reply_state FROM message_receipts WHERE message_id IN (`+in+`) ORDER BY message_id,member_id`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var state ReadState
		var seen, replied sql.NullInt64
		var reply sql.NullString
		if err = rows.Scan(&id, &state.MemberID, &seen, &replied, &reply); err != nil {
			rows.Close()
			return err
		}
		state.SeenAt = optionalMicro(seen)
		state.RepliedAt = optionalMicro(replied)
		state.ReplyState = reply.String
		byID[id].ReadState = append(byID[id].ReadState, state)
	}
	return closeRows(rows, "page read state")
}

func loadMemberReactions(ctx context.Context, db queryer, in string, args []any, byID map[string]*Message, viewer string) error {
	query := `WITH summaries AS (
 SELECT message_id,emoji,min(created_at_us) first_at,count(*) n,max(member_id=?) mine
 FROM message_reactions WHERE message_id IN (` + in + `) GROUP BY message_id,emoji
), ranked AS (
 SELECT *,row_number() OVER(PARTITION BY message_id ORDER BY first_at,emoji) rn,count(*) OVER(PARTITION BY message_id) total FROM summaries
)
SELECT s.message_id,s.sequence,r.emoji,r.first_at,r.n,r.mine,r.rn,r.total,
(SELECT json_group_array(member_id) FROM (SELECT member_id FROM message_reactions WHERE message_id=s.message_id AND emoji=r.emoji ORDER BY created_at_us,member_id LIMIT 3))
FROM message_reaction_state s LEFT JOIN ranked r ON r.message_id=s.message_id AND r.rn<=50
WHERE s.message_id IN (` + in + `) ORDER BY s.message_id,r.rn`
	bound := append([]any{viewer}, args...)
	bound = append(bound, args...)
	rows, err := db.QueryContext(ctx, query, bound...)
	if err != nil {
		return fmt.Errorf("page reactions: %w", err)
	}
	for rows.Next() {
		var id, members string
		var sequence int64
		var emoji sql.NullString
		var first, count, mine, rank, total sql.NullInt64
		if err = rows.Scan(&id, &sequence, &emoji, &first, &count, &mine, &rank, &total, &members); err != nil {
			rows.Close()
			return err
		}
		reactions := &byID[id].Reactions
		reactions.Sequence = sequence
		if !emoji.Valid {
			continue
		}
		summary := ReactionSummary{Emoji: emoji.String, Count: count.Int64, ReactedByCaller: mine.Int64 == 1, MemberIDs: []string{}}
		if err = json.Unmarshal([]byte(members), &summary.MemberIDs); err != nil {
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
	return closeRows(rows, "page reactions")
}

func loadMemberQuestionBatches(ctx context.Context, db queryer, in string, args []any, byID map[string]*Message) error {
	rows, err := db.QueryContext(ctx, `SELECT message_id,answerer_member_id,state,questions_json,answers_json,created_sequence,closed_sequence,closed_by_member_id,closed_at_us,reply_status,reply_message_id FROM question_batches WHERE message_id IN (`+in+`)`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, questions string
		var batch QuestionBatchState
		var answers, closedBy, replyStatus, replyID sql.NullString
		var closedSequence, closedAt sql.NullInt64
		if err = rows.Scan(&id, &batch.AnswererMemberID, &batch.State, &questions, &answers, &batch.CreatedSequence, &closedSequence, &closedBy, &closedAt, &replyStatus, &replyID); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal([]byte(questions), &batch.Questions); err != nil {
			rows.Close()
			return fmt.Errorf("%w: stored questions: %v", ErrInvariant, err)
		}
		if answers.Valid {
			if err = json.Unmarshal([]byte(answers.String), &batch.Answers); err != nil {
				rows.Close()
				return fmt.Errorf("%w: stored answers: %v", ErrInvariant, err)
			}
		}
		batch.Sequence = batch.CreatedSequence
		if closedSequence.Valid {
			batch.Sequence = closedSequence.Int64
		}
		batch.ClosedAt = optionalMicro(closedAt)
		batch.ClosedByMemberID = closedBy.String
		batch.ReplyStatus = replyStatus.String
		batch.ReplyMessageID = replyID.String
		byID[id].QuestionBatch = &batch
	}
	return closeRows(rows, "page question batches")
}

func loadMemberMentions(ctx context.Context, db queryer, in string, args []any, byID map[string]*Message) error {
	rows, err := db.QueryContext(ctx, `SELECT mm.message_id,mm.start,mm.length,mm.kind,mm.target_id,mm.source,m.display_name,m.status,c.name,c.status
FROM message_mentions mm LEFT JOIN members m ON mm.kind='member' AND m.member_id=mm.target_id
LEFT JOIN channels c ON mm.kind='channel' AND c.channel_id=mm.target_id AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=c.channel_id) WHERE mm.message_id IN (`+in+`) ORDER BY mm.message_id,mm.position`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var mention Mention
		var memberName, memberStatus, channelName, channelStatus sql.NullString
		if err = rows.Scan(&id, &mention.Start, &mention.Length, &mention.Kind, &mention.TargetID, &mention.Source, &memberName, &memberStatus, &channelName, &channelStatus); err != nil {
			rows.Close()
			return err
		}
		switch {
		case mention.Kind == "member" && memberName.Valid:
			name := memberName.String
			mention.Name = &name
			mention.State = memberStatus.String
		case mention.Kind == "member":
			rows.Close()
			return fmt.Errorf("%w: mention of unknown member %s", ErrInvariant, mention.TargetID)
		case channelName.Valid:
			name := channelName.String
			mention.Name = &name
			mention.State = channelStatus.String
		default:
			mention.State = "deleted"
		}
		byID[id].Mentions = append(byID[id].Mentions, mention)
	}
	return closeRows(rows, "page mentions")
}

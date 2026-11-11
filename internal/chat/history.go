package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	defaultHistoryLimit = 50
	maxHistoryLimit     = 100
)

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// GetMessageFor reads one message for a member: its reactions say which
// emoji that member reacted with. An empty viewer reads them as no one's.
func (r *Repository) GetMessageFor(ctx context.Context, viewer EventViewer, messageID string) (Message, error) {
	if err := identity.Validate(messageID, "msg"); err != nil {
		return Message{}, ErrNotFound
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Message{}, err
	}
	defer tx.Rollback()
	if err := readableMessage(ctx, tx, viewer, messageID); err != nil {
		return Message{}, err
	}
	message, err := loadMessage(ctx, tx, viewer.MemberID, messageID, r.messageReadAfterEnvelope)
	if err != nil {
		return Message{}, err
	}
	return message, tx.Commit()
}

func (r *Repository) ListMessages(ctx context.Context, filter MessageFilter) (MessagePage, error) {
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return MessagePage{}, err
	}
	defer tx.Rollback()
	page, err := listMessages(ctx, tx, filter, r.messageReadAfterEnvelope)
	if err != nil {
		return MessagePage{}, err
	}
	if filter.Text != "" {
		// Excerpts come from the same read as the page.
		expression, err := searchExpression(filter.Text)
		if err != nil {
			return MessagePage{}, err
		}
		for index := range page.Messages {
			message := &page.Messages[index]
			if message.SearchExcerpt, message.SearchFiles, err = searchExcerpt(ctx, tx, expression, message.AcceptedSequence, message.ContentText,
				mentionRuneSpans(message.Mentions), int(r.settings.Get().ExcerptBytes), message.Attachments); err != nil {
				return MessagePage{}, err
			}
		}
	}
	return page, tx.Commit()
}

func listMessages(ctx context.Context, database queryer, filter MessageFilter, afterEnvelope ...func()) (MessagePage, error) {
	if filter.AfterSequence < 0 {
		return MessagePage{}, fmt.Errorf("%w: history cursor cannot be negative", ErrInvalidRequest)
	}
	if filter.AtOrBeforeSequence != nil && *filter.AtOrBeforeSequence < 0 {
		return MessagePage{}, fmt.Errorf("%w: backward history cursor cannot be negative", ErrInvalidRequest)
	}
	if filter.AtOrBeforeSequence != nil && (filter.AfterSequenceSet || filter.AfterSequence != 0) {
		return MessagePage{}, fmt.Errorf("%w: history cursors are mutually exclusive", ErrInvalidRequest)
	}
	if filter.Limit == 0 {
		filter.Limit = defaultHistoryLimit
	}
	if filter.Limit < 1 || filter.Limit > maxHistoryLimit {
		return MessagePage{}, fmt.Errorf("%w: history limit must be between 1 and %d", ErrInvalidRequest, maxHistoryLimit)
	}
	if !filter.CreatedAtOrAfter.IsZero() && !filter.CreatedBefore.IsZero() &&
		!filter.CreatedAtOrAfter.Before(filter.CreatedBefore) {
		return MessagePage{}, fmt.Errorf("%w: history created-time bounds are empty or reversed", ErrInvalidRequest)
	}
	if err := validateOptionalID(filter.ChannelID, "chn"); err != nil {
		return MessagePage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if err := validateOptionalID(filter.SenderMemberID, "mem"); err != nil {
		return MessagePage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if err := validateOptionalID(filter.RecipientMemberID, "mem"); err != nil {
		return MessagePage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if err := validateOptionalID(filter.InvolvingMemberID, "mem"); err != nil {
		return MessagePage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if err := validateOptionalID(filter.ReplyToMessageID, "msg"); err != nil {
		return MessagePage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if err := validateOptionalID(filter.MentionsMemberID, "mem"); err != nil {
		return MessagePage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if filter.Priority != "" {
		switch filter.Priority {
		case "urgent", "normal", "low":
		default:
			return MessagePage{}, fmt.Errorf("%w: %s", ErrInvalidRequest, PriorityRefusal)
		}
	}
	var expression string
	if filter.Text != "" {
		var err error
		if expression, err = searchExpression(filter.Text); err != nil {
			return MessagePage{}, err
		}
	}

	query, args := historyQuerySQL(filter, expression)
	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		return MessagePage{}, fmt.Errorf("list message history: %w", err)
	}
	var messages []Message
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			rows.Close()
			return MessagePage{}, err
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return MessagePage{}, fmt.Errorf("iterate message history: %w", err)
	}
	if err := rows.Close(); err != nil {
		return MessagePage{}, fmt.Errorf("close message history rows: %w", err)
	}
	hasMore := len(messages) > filter.Limit
	if hasMore {
		messages = messages[:filter.Limit]
	}
	if filter.AtOrBeforeSequence != nil {
		slices.Reverse(messages)
	}
	for _, hook := range afterEnvelope {
		if hook != nil {
			hook()
		}
	}
	for index := range messages {
		recipients, err := loadMessageRecipients(ctx, database, messages[index].ID)
		if err != nil {
			return MessagePage{}, err
		}
		messages[index].RecipientIDs = recipients
		if messages[index].Attachments, err = loadMessageAttachments(ctx, database, messages[index].ID); err != nil {
			return MessagePage{}, err
		}
		if messages[index].ReadState, err = loadReadState(ctx, database, messages[index].ID); err != nil {
			return MessagePage{}, err
		}
		if messages[index].Reactions, err = loadMessageReactions(ctx, database, messages[index].ID, filter.Viewer.MemberID); err != nil {
			return MessagePage{}, err
		}
		if messages[index].QuestionBatch, err = loadMessageQuestionBatch(ctx, database, messages[index].ID); err != nil {
			return MessagePage{}, err
		}
		if messages[index].Mentions, err = loadMessageMentions(ctx, database, messages[index].ID); err != nil {
			return MessagePage{}, err
		}
	}
	page := MessagePage{Messages: messages, NextAfterSequence: filter.AfterSequence, HasMore: hasMore}
	if filter.AtOrBeforeSequence != nil {
		if hasMore && len(messages) > 0 {
			next := messages[0].AcceptedSequence - 1
			page.NextAtOrBeforeSequence = &next
		}
	} else if len(messages) > 0 {
		page.NextAfterSequence = messages[len(messages)-1].AcceptedSequence
	}
	return page, nil
}

// historyQuerySQL is the page query and its arguments for a validated filter.
func historyQuerySQL(filter MessageFilter, expression string) (string, []any) {
	// One index drives the walk (room.md R-13), so a page costs the matches it
	// walks and not the room's history. Every other filter stays a predicate.
	driver := historyDriver(filter, expression)
	query := driver.with + strings.SplitN(messageSelect, "\nFROM messages m", 2)[0] + driver.from +
		"\nLEFT JOIN message_bridge_sources s ON s.message_id = m.message_id"
	args := append([]any(nil), driver.withArgs...)
	args = append(args, driver.fromArgs...)
	if filter.AtOrBeforeSequence != nil {
		query += " WHERE " + driver.sequence + " <= ?"
		args = append(args, *filter.AtOrBeforeSequence)
	} else {
		query += " WHERE " + driver.sequence + " > ?"
		args = append(args, filter.AfterSequence)
	}
	common, commonArgs := historyMessagePredicates(filter, expression, driver.match == "")
	query += common
	args = append(args, commonArgs...)
	if filter.RecipientMemberID != "" {
		query += " AND mr.recipient_member_id = ?"
		args = append(args, filter.RecipientMemberID)
	}
	// EXISTS lists a message once however often it mentions the member.
	if filter.MentionsMemberID != "" && driver.covers != "mentions" {
		query += ` AND EXISTS (SELECT 1 FROM message_mentions mm
WHERE mm.kind = 'member' AND mm.target_id = ? AND mm.message_id = m.message_id)`
		args = append(args, filter.MentionsMemberID)
	}
	if filter.InvolvingMemberID != "" && driver.covers != "involving" && !driver.cutsInvolving {
		predicate, predicateArgs := historyInvolvingPredicate(filter.InvolvingMemberID)
		query += predicate
		args = append(args, predicateArgs...)
	}
	if driver.match != "" {
		query += driver.match
		args = append(args, expression)
	}
	if filter.AtOrBeforeSequence != nil {
		query += " ORDER BY " + driver.sequence + " DESC LIMIT ?"
	} else {
		query += " ORDER BY " + driver.sequence + " LIMIT ?"
	}
	args = append(args, filter.Limit+1)
	return query, args
}

// historyInvolvingPredicate keeps the messages a member sent, received or was
// directly replied to on (alias m).
func historyInvolvingPredicate(member string) (string, []any) {
	return ` AND (m.sender_member_id = ? OR EXISTS (
SELECT 1 FROM message_recipients mr WHERE mr.message_id = m.message_id AND mr.recipient_member_id = ?
) OR (m.reply_to_sender_member_id = ? AND NOT EXISTS(SELECT 1 FROM messages original JOIN channel_deletions cd ON cd.channel_id=original.channel_id WHERE original.message_id=m.reply_to_message_id)))`, []any{member, member, member}
}

// historyMessagePredicates are the filters that read only the message row
// (alias m): channel visibility, time bounds, channel, sender, reply target,
// priority and, when inline, the search. A driver that limits its own rows
// applies the same predicates first, so its page is exact.
func historyMessagePredicates(filter MessageFilter, expression string, inlineSearch bool) (string, []any) {
	predicate, args := readableChannelSQL("c", filter.Viewer)
	query := " AND EXISTS(SELECT 1 FROM channels c WHERE c.channel_id=m.channel_id AND " + predicate + ")"
	if !filter.CreatedAtOrAfter.IsZero() {
		query += " AND m.created_at_us >= ?"
		args = append(args, filter.CreatedAtOrAfter.UTC().UnixMicro())
	}
	if !filter.CreatedBefore.IsZero() {
		query += " AND m.created_at_us < ?"
		args = append(args, filter.CreatedBefore.UTC().UnixMicro())
	}
	if filter.ChannelID != "" {
		query += " AND m.channel_id = ?"
		args = append(args, filter.ChannelID)
	}
	if filter.SenderMemberID != "" {
		query += " AND m.sender_member_id = ?"
		args = append(args, filter.SenderMemberID)
	}
	if filter.ReplyToMessageID != "" {
		query += " AND m.reply_to_message_id = ? AND NOT EXISTS(SELECT 1 FROM messages original JOIN channel_deletions cd ON cd.channel_id=original.channel_id WHERE original.message_id=m.reply_to_message_id)"
		args = append(args, filter.ReplyToMessageID)
	}
	if filter.Priority != "" {
		query += " AND m.priority = ?"
		args = append(args, filter.Priority)
	}
	if expression != "" {
		query += " AND NOT EXISTS(SELECT 1 FROM messages original JOIN channel_deletions cd ON cd.channel_id=original.channel_id WHERE original.message_id=m.regarding_message_id)"
	}
	if inlineSearch && expression != "" {
		// In one channel the channel's order drives and the match set is only
		// looked up; the unary plus keeps the planner from walking the matches.
		column := "m.accepted_sequence"
		if filter.ChannelID != "" {
			column = "+m.accepted_sequence"
		}
		query += " AND " + column + " IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?)"
		args = append(args, expression)
	}
	return query, args
}

// historyQuery is the driving side of a history walk: the FROM clause, the
// column the page is ordered and cursored by, and the predicates the driver adds.
type historyQuery struct {
	with     string
	withArgs []any
	from     string
	fromArgs []any
	sequence string
	// covers names the filter the driver already answers exactly.
	covers string
	// cutsInvolving is set when the driver's own cut already applies the
	// involving filter, so a page past it is not short of matches.
	cutsInvolving bool
	// match is non-empty when the full-text index drives and carries the search.
	match string
}

// historyDriver picks one index to walk, in this order: the recipient's, the
// mentioned member's, the sender's, the member's involvement, the full-text
// index. Without any of these the sequence index is the walk.
func historyDriver(filter MessageFilter, expression string) historyQuery {
	// The drivers that gather rows before the page is cut (mentions and
	// involvement) stop each gathering at one page plus one row: they apply the
	// message predicates first, in the same order the page will be read.
	bound, order := ">", ""
	var bounds any = filter.AfterSequence
	if filter.AtOrBeforeSequence != nil {
		bound, bounds, order = "<=", *filter.AtOrBeforeSequence, " DESC"
	}
	common, commonArgs := historyMessagePredicates(filter, expression, true)
	limit := filter.Limit + 1
	switch {
	case filter.RecipientMemberID != "":
		return historyQuery{
			from:     "\nFROM message_recipients mr INDEXED BY message_recipients_member_sequence JOIN messages m ON m.message_id = mr.message_id",
			sequence: "mr.accepted_sequence",
			covers:   "recipient",
		}
	case filter.MentionsMemberID != "":
		// Any filter the outer query would add goes inside the cut, or a match
		// past the first page plus one mentions is dropped.
		cut, cutArgs := common, commonArgs
		if filter.InvolvingMemberID != "" {
			predicate, predicateArgs := historyInvolvingPredicate(filter.InvolvingMemberID)
			cut += predicate
			cutArgs = append(append([]any(nil), commonArgs...), predicateArgs...)
		}
		args := append([]any{filter.MentionsMemberID, bounds}, cutArgs...)
		return historyQuery{
			from: "\nFROM (SELECT m.message_id AS message_id, mm.accepted_sequence AS sequence FROM message_mentions mm INDEXED BY message_mentions_by_target_sequence JOIN messages m ON m.message_id = mm.message_id " +
				"WHERE mm.kind = 'member' AND mm.target_id = ? AND mm.accepted_sequence " + bound + " ?" + cut +
				// A message that mentions the member twice lists once: at its first mention.
				" AND mm.position = (SELECT min(x.position) FROM message_mentions x WHERE x.message_id = mm.message_id AND x.kind = 'member' AND x.target_id = mm.target_id)" +
				" ORDER BY mm.accepted_sequence" + order + " LIMIT ?) mx CROSS JOIN messages m ON m.message_id = mx.message_id",
			fromArgs:      append(args, limit),
			sequence:      "mx.sequence",
			covers:        "mentions",
			cutsInvolving: filter.InvolvingMemberID != "",
		}
	case filter.SenderMemberID != "":
		return historyQuery{from: "\nFROM messages m INDEXED BY messages_by_sender_sequence", sequence: "m.accepted_sequence"}
	case filter.InvolvingMemberID != "":
		// The member's own messages, messages to them, and direct replies to
		// their messages, each read from its index and cut at one page plus one.
		member := filter.InvolvingMemberID
		branch := func(columns, from, where string) string {
			return "SELECT sequence FROM (SELECT " + columns + " AS sequence " + from + " WHERE " + where + " " + bound + " ?" + common +
				" ORDER BY sequence" + order + " LIMIT ?)"
		}
		var withArgs []any
		for i := 0; i < 3; i++ {
			withArgs = append(withArgs, member, bounds)
			withArgs = append(withArgs, commonArgs...)
			withArgs = append(withArgs, limit)
		}
		return historyQuery{
			with: "WITH involving(sequence) AS (\n" +
				branch("m.accepted_sequence", "FROM messages m INDEXED BY messages_by_sender_sequence", "m.sender_member_id = ? AND m.accepted_sequence") +
				"\nUNION " + branch("mr.accepted_sequence", "FROM message_recipients mr INDEXED BY message_recipients_member_sequence JOIN messages m ON m.message_id = mr.message_id", "mr.recipient_member_id = ? AND mr.accepted_sequence") +
				"\nUNION " + branch("m.accepted_sequence", "FROM messages m INDEXED BY messages_by_reply_sender", "m.reply_to_sender_member_id = ? AND NOT EXISTS(SELECT 1 FROM messages original JOIN channel_deletions cd ON cd.channel_id=original.channel_id WHERE original.message_id=m.reply_to_message_id) AND m.accepted_sequence") + ")\n",
			withArgs: withArgs,
			from:     "\nFROM involving CROSS JOIN messages m ON m.accepted_sequence = involving.sequence",
			sequence: "involving.sequence",
			covers:   "involving",
		}
	case filter.ChannelID != "" && expression != "":
		// One channel's search walks the channel in order and stops at the page;
		// the full-text index only says which sequences match.
		return historyQuery{from: "\nFROM messages m INDEXED BY messages_by_channel_sequence", sequence: "m.accepted_sequence"}
	case expression != "":
		return historyQuery{
			from:     "\nFROM messages_fts CROSS JOIN messages m ON m.accepted_sequence = messages_fts.rowid",
			sequence: "messages_fts.rowid",
			match:    " AND messages_fts MATCH ?",
		}
	}
	return historyQuery{from: "\nFROM messages m", sequence: "m.accepted_sequence"}
}

const messageSelect = `SELECT
m.message_id, m.accepted_sequence, m.sender_member_id, m.channel_id,
m.content_format, CASE WHEN EXISTS(SELECT 1 FROM messages original JOIN channel_deletions cd ON cd.channel_id=original.channel_id WHERE original.message_id=m.regarding_message_id) THEN CAST(substr(CAST(m.content_text AS BLOB),1,m.regarding_excerpt_at)||'(deleted)' AS TEXT) ELSE m.content_text END, m.priority,
CASE WHEN EXISTS(SELECT 1 FROM messages original JOIN channel_deletions cd ON cd.channel_id=original.channel_id WHERE original.message_id=m.reply_to_message_id) THEN NULL ELSE m.reply_to_message_id END,
m.selector_provenance_json, m.correlation_id, m.created_at_us, m.reply_by_us,m.regarding_message_id,
s.service_id, s.plugin_id, s.external_system, s.external_actor_ref,
(SELECT CASE WHEN kind='system' THEN display_name ELSE '' END FROM members WHERE member_id=m.sender_member_id)
FROM messages m
LEFT JOIN message_bridge_sources s ON s.message_id = m.message_id`

func scanMessage(row rowScanner) (Message, error) {
	var message Message
	var reply, selector, correlation, regarding sql.NullString
	var sourceServiceID, sourcePluginID, externalSystem, externalActorRef sql.NullString
	var createdAt int64
	var replyBy sql.NullInt64
	if err := row.Scan(
		&message.ID, &message.AcceptedSequence, &message.SenderMemberID,
		&message.ChannelID, &message.ContentFormat, &message.ContentText,
		&message.Priority, &reply, &selector, &correlation, &createdAt, &replyBy, &regarding,
		&sourceServiceID, &sourcePluginID, &externalSystem, &externalActorRef, &message.SenderLabel,
	); err != nil {
		return Message{}, fmt.Errorf("scan message: %w", err)
	}
	message.ReplyToMessageID = reply.String
	message.RegardingMessageID = regarding.String
	if selector.Valid {
		message.SelectorProvenance = []byte(selector.String)
	}
	message.CorrelationID = correlation.String
	message.CreatedAt = fromUnixMicro(createdAt)
	message.ReplyBy = optionalMicro(replyBy)
	if sourceServiceID.Valid {
		if !sourcePluginID.Valid || !externalSystem.Valid || !externalActorRef.Valid {
			return Message{}, fmt.Errorf("%w: partial bridge message source", ErrInvariant)
		}
		message.Source = &BridgeSource{Kind: "bridge", ServiceID: sourceServiceID.String,
			PluginID: sourcePluginID.String, ExternalSystem: externalSystem.String,
			ExternalActorRef: externalActorRef.String}
	}
	return message, nil
}

func loadMessage(ctx context.Context, database queryer, viewer, messageID string, afterEnvelope ...func()) (Message, error) {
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

func loadSendMessageResultTx(ctx context.Context, tx *sql.Tx, viewer, messageID string) (SendMessageResult, error) {
	message, err := loadMessage(ctx, tx, viewer, messageID)
	if err != nil {
		return SendMessageResult{}, err
	}
	return SendMessageResult{Message: message}, nil
}

func validateOptionalID(value, prefix string) error {
	if value == "" {
		return nil
	}
	if err := identity.Validate(value, prefix); err != nil {
		return fmt.Errorf("invalid %s filter", strings.TrimSpace(prefix))
	}
	return nil
}

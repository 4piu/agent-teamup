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

// GetMessage and ListMessages intentionally do not accept Actor. R3 must
// authenticate an active room member before exposing these room-wide reads.
func (r *Repository) GetMessage(ctx context.Context, messageID string) (Message, error) {
	if err := identity.Validate(messageID, "msg"); err != nil {
		return Message{}, ErrNotFound
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Message{}, err
	}
	defer tx.Rollback()
	message, err := loadMessage(ctx, tx, messageID, r.messageReadAfterEnvelope)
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
	return page, tx.Commit()
}

func listMessages(ctx context.Context, database queryer, filter MessageFilter, afterEnvelope ...func()) (MessagePage, error) {
	if filter.Importance != "" {
		return MessagePage{}, fmt.Errorf("%w: importance filter is unsupported", ErrInvalidRequest)
	}
	filter.Importance = filter.Priority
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
	if err := validateOptionalID(filter.ReplyToMessageID, "msg"); err != nil {
		return MessagePage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if filter.Importance != "" {
		switch filter.Importance {
		case "normal", "priority":
		default:
			return MessagePage{}, fmt.Errorf("%w: invalid importance filter", ErrInvalidRequest)
		}
	}

	query := messageSelect
	var args []any
	if filter.AtOrBeforeSequence != nil {
		query += " WHERE m.accepted_sequence <= ?"
		args = append(args, *filter.AtOrBeforeSequence)
	} else {
		query += " WHERE m.accepted_sequence > ?"
		args = append(args, filter.AfterSequence)
	}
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
	if filter.RecipientMemberID != "" {
		query += ` AND EXISTS (SELECT 1 FROM message_recipients mr
WHERE mr.message_id = m.message_id AND mr.recipient_member_id = ?)`
		args = append(args, filter.RecipientMemberID)
	}
	if filter.ReplyToMessageID != "" {
		query += " AND m.reply_to_message_id = ?"
		args = append(args, filter.ReplyToMessageID)
	}
	if filter.Importance != "" {
		query += " AND m.importance = ?"
		args = append(args, filter.Importance)
	}
	if filter.AtOrBeforeSequence != nil {
		query += " ORDER BY m.accepted_sequence DESC, m.message_id DESC LIMIT ?"
	} else {
		query += " ORDER BY m.accepted_sequence, m.message_id LIMIT ?"
	}
	args = append(args, filter.Limit+1)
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

func (r *Repository) ListInbox(ctx context.Context, memberID string, afterSequence int64, limit int) (MessagePage, error) {
	return r.ListInboxPage(ctx, memberID, MessageFilter{AfterSequence: afterSequence, Limit: limit})
}

// ListInboxPage applies the same forward or inclusive-backward pagination as
// ListMessages while forcing the immutable recipient filter to memberID.
func (r *Repository) ListInboxPage(ctx context.Context, memberID string, filter MessageFilter) (MessagePage, error) {
	if err := identity.Validate(memberID, "mem"); err != nil {
		return MessagePage{}, fmt.Errorf("%w: invalid inbox member ID", ErrInvalidRequest)
	}
	if filter.RecipientMemberID != "" && filter.RecipientMemberID != memberID {
		return MessagePage{}, fmt.Errorf("%w: inbox recipient filter cannot be overridden", ErrInvalidRequest)
	}
	filter.RecipientMemberID = memberID
	return r.ListMessages(ctx, filter)
}

func (r *Repository) GetInboxCursor(ctx context.Context, memberID string) (int64, error) {
	if err := identity.Validate(memberID, "mem"); err != nil {
		return 0, fmt.Errorf("%w: invalid inbox member ID", ErrInvalidRequest)
	}
	var cursor int64
	err := r.store.DB().QueryRowContext(ctx,
		"SELECT through_sequence FROM inbox_cursors WHERE member_id = ?", memberID,
	).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("read inbox cursor: %w", err)
	}
	return cursor, nil
}

func (r *Repository) AdvanceInboxCursor(ctx context.Context, actor Actor, throughSequence int64) (int64, error) {
	if throughSequence < 0 {
		return 0, fmt.Errorf("%w: inbox cursor cannot be negative", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var cursor int64
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		member, err := r.authorizeMessageSender(ctx, tx, actor)
		if err != nil {
			return err
		}
		var watermark int64
		if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(sequence), 0) FROM durable_events").Scan(&watermark); err != nil {
			return fmt.Errorf("read durable watermark: %w", err)
		}
		if throughSequence > watermark {
			return ErrCursorBeyondWatermark
		}
		result, err := tx.ExecContext(ctx, `UPDATE inbox_cursors SET
through_sequence = max(through_sequence, ?), updated_at_us = max(updated_at_us, ?)
WHERE member_id = ?`, throughSequence, r.now().UnixMicro(), member.ID)
		if err != nil {
			return fmt.Errorf("advance inbox cursor: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("%w: member has no inbox cursor", ErrInvariant)
		}
		if err := tx.QueryRowContext(ctx,
			"SELECT through_sequence FROM inbox_cursors WHERE member_id = ?", member.ID,
		).Scan(&cursor); err != nil {
			return fmt.Errorf("read advanced inbox cursor: %w", err)
		}
		return nil
	})
	return cursor, err
}

const messageSelect = `SELECT
m.message_id, m.accepted_sequence, m.sender_member_id, m.channel_id,
m.content_format, m.content_text, m.importance, m.reply_to_message_id,
m.selector_provenance_json, m.correlation_id, m.created_at_us,
s.service_id, s.plugin_id, s.external_system, s.external_actor_ref
FROM messages m
LEFT JOIN message_bridge_sources s ON s.message_id = m.message_id`

func scanMessage(row rowScanner) (Message, error) {
	var message Message
	var reply, selector, correlation sql.NullString
	var sourceServiceID, sourcePluginID, externalSystem, externalActorRef sql.NullString
	var createdAt int64
	if err := row.Scan(
		&message.ID, &message.AcceptedSequence, &message.SenderMemberID,
		&message.ChannelID, &message.ContentFormat, &message.ContentText,
		&message.Importance, &reply, &selector, &correlation, &createdAt,
		&sourceServiceID, &sourcePluginID, &externalSystem, &externalActorRef,
	); err != nil {
		return Message{}, fmt.Errorf("scan message: %w", err)
	}
	message.ReplyToMessageID = reply.String
	message.Priority = message.Importance
	if selector.Valid {
		message.SelectorProvenance = []byte(selector.String)
	}
	message.CorrelationID = correlation.String
	message.CreatedAt = fromUnixMicro(createdAt)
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

func loadMessage(ctx context.Context, database queryer, messageID string, afterEnvelope ...func()) (Message, error) {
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
	message.RecipientIDs, err = loadMessageRecipients(ctx, database, messageID)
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

func loadSendMessageResultTx(ctx context.Context, tx *sql.Tx, messageID string) (SendMessageResult, error) {
	message, err := loadMessage(ctx, tx, messageID)
	if err != nil {
		return SendMessageResult{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT d.delivery_id, cs.sequence,
d.recipient_member_id
FROM deliveries d
JOIN delivery_creation_sequences cs ON cs.delivery_id = d.delivery_id
WHERE d.message_id = ? AND d.predecessor_delivery_id IS NULL
ORDER BY d.recipient_member_id, d.delivery_id`, messageID)
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("load initial deliveries: %w", err)
	}
	defer rows.Close()
	var deliveries []InitialDelivery
	for rows.Next() {
		var delivery InitialDelivery
		if err := rows.Scan(&delivery.ID, &delivery.CreationSequence, &delivery.RecipientMemberID); err != nil {
			return SendMessageResult{}, fmt.Errorf("scan initial delivery: %w", err)
		}
		delivery.InitialState = "pending"
		deliveries = append(deliveries, delivery)
	}
	if err := rows.Err(); err != nil {
		return SendMessageResult{}, fmt.Errorf("load initial deliveries: %w", err)
	}
	return SendMessageResult{Message: message, Deliveries: deliveries}, nil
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

package chat

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/storage"
	"time"
	"unicode/utf8"
)

type ReadState struct {
	MemberID   string
	SeenAt     *time.Time
	RepliedAt  *time.Time
	ReplyState string
	OwesReply  bool
}
type InboxFilter struct {
	AfterSequence int64
	ChannelID     string
	Limit         int
}
type InboxCounts struct {
	UnseenTotal  int64
	UnseenUrgent int64
}
type InboxPage struct {
	Messages          []Message
	HasMore           bool
	NextAfterSequence int64
	Counts            InboxCounts
}

// insertMessageReceiptsTx opens a receipt per recipient. An agent other than the
// sender holds the message's reply_by as its open deadline only when it owes a reply.
func insertMessageReceiptsTx(ctx context.Context, tx *sql.Tx, messageID, senderID string, sequence int64, replyByUS any, recipients []string, owing map[string]bool) error {
	for _, id := range recipients {
		if _, err := tx.ExecContext(ctx, `INSERT INTO message_receipts(message_id,member_id,accepted_sequence,open_reply_by_us,channel_id,owes_reply)
SELECT ?,?,?,CASE WHEN ? AND ?<>? AND kind='agent' THEN ? END,(SELECT channel_id FROM messages WHERE message_id=?),? FROM members WHERE member_id=?`, messageID, id, sequence, owing[id], id, senderID, replyByUS, messageID, owing[id], id); err != nil {
			return fmt.Errorf("insert receipt: %w", err)
		}
	}
	return nil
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
func optionalMicro(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	at := fromUnixMicro(v.Int64)
	return &at
}

// ListInbox reads unseen receipts without changing their presentation time.
func (r *Repository) ListInbox(ctx context.Context, memberID string, filter InboxFilter) (InboxPage, error) {
	if identity.Validate(memberID, "mem") != nil {
		return InboxPage{}, fmt.Errorf("%w: invalid inbox member ID", ErrInvalidRequest)
	}
	if filter.AfterSequence < 0 {
		return InboxPage{}, fmt.Errorf("%w: inbox cursor cannot be negative", ErrInvalidRequest)
	}
	if filter.Limit == 0 {
		filter.Limit = defaultHistoryLimit
	}
	if filter.Limit < 1 || filter.Limit > maxHistoryLimit {
		return InboxPage{}, fmt.Errorf("%w: inbox limit must be between 1 and %d", ErrInvalidRequest, maxHistoryLimit)
	}
	if err := validateOptionalID(filter.ChannelID, "chn"); err != nil {
		return InboxPage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return InboxPage{}, err
	}
	defer tx.Rollback()
	visible, args := readableChannelSQL("c", EventViewer{MemberID: memberID})
	query := `SELECT e.message_id,e.accepted_sequence FROM message_receipts e JOIN messages m ON m.message_id=e.message_id JOIN channels c ON c.channel_id=m.channel_id WHERE e.member_id=? AND e.seen_at_us IS NULL AND e.accepted_sequence>? AND ` + visible
	args = append([]any{memberID, filter.AfterSequence}, args...)
	if filter.ChannelID != "" {
		query += " AND m.channel_id=?"
		args = append(args, filter.ChannelID)
	}
	query += " ORDER BY e.accepted_sequence LIMIT ?"
	args = append(args, filter.Limit+1)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return InboxPage{}, err
	}
	type item struct {
		id  string
		seq int64
	}
	var items []item
	for rows.Next() {
		var v item
		if err := rows.Scan(&v.id, &v.seq); err != nil {
			rows.Close()
			return InboxPage{}, err
		}
		items = append(items, v)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return InboxPage{}, err
	}
	if err := rows.Close(); err != nil {
		return InboxPage{}, err
	}
	page := InboxPage{Messages: []Message{}, NextAfterSequence: filter.AfterSequence, HasMore: len(items) > filter.Limit}
	if page.HasMore {
		items = items[:filter.Limit]
	}
	for _, v := range items {
		m, err := loadMessage(ctx, tx, memberID, v.id, r.messageReadAfterEnvelope)
		if err != nil {
			return InboxPage{}, err
		}
		complete := len(m.ContentText) <= int(r.settings.Get().ExcerptBytes)
		m.Complete = &complete
		page.Messages = append(page.Messages, m)
		page.NextAfterSequence = v.seq
	}
	page.Counts, err = inboxCounts(ctx, tx, memberID)
	return page, err
}
func inboxCounts(ctx context.Context, db queryer, memberID string) (InboxCounts, error) {
	summary, err := unreadSummary(ctx, db, memberID)
	return InboxCounts{UnseenTotal: summary.Total, UnseenUrgent: summary.Urgent}, err
}

// UnreadChannel is one channel's unread messages for a member.
type UnreadChannel struct {
	ChannelID            string
	Unread               int64
	FirstUnreadMessageID string
	FirstUnreadSequence  int64
}

// UnreadSummary is the inbox's unseen set grouped by channel (room.md §10.4).
type UnreadSummary struct {
	ThroughSequence int64
	Total           int64
	Urgent          int64
	Channels        []UnreadChannel
}

// unreadSummaryQuery reads the member's unseen receipts from the per-channel
// index: the count, the urgent count and (the bare column of min) the first
// unread message, per channel, in channel ID order.
const unreadSummaryQuery = `SELECT e.channel_id,count(*),coalesce(sum(m.priority='urgent'),0),min(e.accepted_sequence),e.message_id
FROM message_receipts e INDEXED BY message_receipts_unseen_channel JOIN messages m ON m.message_id=e.message_id JOIN channels c ON c.channel_id=e.channel_id
WHERE e.member_id=? AND e.seen_at_us IS NULL AND %s
GROUP BY e.channel_id ORDER BY e.channel_id`

// UnreadSummary answers GET /v1/members/{id}/unread from one read.
func (r *Repository) UnreadSummary(ctx context.Context, memberID string) (UnreadSummary, error) {
	if err := identity.Validate(memberID, "mem"); err != nil {
		return UnreadSummary{}, fmt.Errorf("%w: invalid member ID", ErrInvalidRequest)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return UnreadSummary{}, err
	}
	defer tx.Rollback()
	return unreadSummary(ctx, tx, memberID)
}

func unreadSummary(ctx context.Context, db queryer, memberID string) (UnreadSummary, error) {
	summary := UnreadSummary{Channels: []UnreadChannel{}}
	var err error
	if summary.ThroughSequence, err = storage.ProjectSequenceWatermark(ctx, db); err != nil {
		return UnreadSummary{}, err
	}
	visible, args := readableChannelSQL("c", EventViewer{MemberID: memberID})
	rows, err := db.QueryContext(ctx, fmt.Sprintf(unreadSummaryQuery, visible), append([]any{memberID}, args...)...)
	if err != nil {
		return UnreadSummary{}, fmt.Errorf("unread summary: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item UnreadChannel
		var urgent int64
		if err := rows.Scan(&item.ChannelID, &item.Unread, &urgent, &item.FirstUnreadSequence, &item.FirstUnreadMessageID); err != nil {
			return UnreadSummary{}, err
		}
		summary.Total += item.Unread
		summary.Urgent += urgent
		summary.Channels = append(summary.Channels, item)
	}
	return summary, rows.Err()
}

// Every receipt change appends one hint; the read state itself is read fresh.
func (r *Repository) appendReadStateEventTx(ctx context.Context, tx *sql.Tx, actor Actor, messageID string) error {
	return r.appendEvent(ctx, tx, actor, "message.read_state.updated", "message", messageID, nil)
}

// memberLabel is the display name, suffixed with the ID's tail when another
// member shares that name.
func memberLabel(ctx context.Context, database queryer, memberID, displayName string) (string, error) {
	var shared bool
	if err := database.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM members
WHERE display_name = ? AND member_id <> ?)`, displayName, memberID).Scan(&shared); err != nil {
		return "", fmt.Errorf("check member label: %w", err)
	}
	if !shared {
		return displayName, nil
	}
	return displayName + " (" + memberID[len(memberID)-8:] + ")", nil
}

func excerptText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

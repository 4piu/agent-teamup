package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
)

// Mailbox entry states. An entry leaves
// unread once, by the recipient's acknowledgment or by closing.
const (
	EntryUnread       = "unread"
	EntryAcknowledged = "acknowledged"
	EntryClosed       = "closed"

	ClosedRecipientDismissed = "recipient_dismissed"
	ClosedChannelDeleted     = "channel_deleted"

	// AckNotFound reports an acknowledged ID that is not the caller's, or was
	// purged with its channel.
	AckNotFound = "not_found"

	// mailboxHintLimit bounds the sender and priority hints of a summary. It
	// is presentation only: the inbox lists every unread item.
	mailboxHintLimit = 3
)

// ReadState is one recipient's entry state on a message.
type ReadState struct {
	MemberID       string
	State          string
	SeenAt         *time.Time
	AcknowledgedAt *time.Time
	ClosedReason   string
	ClosedAt       *time.Time
	RepliedAt      *time.Time
	ReplyState     string
}

// Notice is a private, self-contained mailbox item. Notices are never chat.
type Notice struct {
	ID             string
	OwnerMemberID  string
	Sequence       int64
	Kind           string
	Body           json.RawMessage
	State          string
	CreatedAt      time.Time
	AcknowledgedAt *time.Time
}

// DeliveryClosedNotice is the body of a delivery_closed notice. It copies
// what the sender needs, because the message may be purged.
type DeliveryClosedNotice struct {
	MessageID         string `json:"message_id"`
	ChannelID         string `json:"channel_id"`
	ChannelName       string `json:"channel_name"`
	RecipientMemberID string `json:"recipient_member_id"`
	RecipientLabel    string `json:"recipient_label"`
	ClosedReason      string `json:"closed_reason"`
	Excerpt           string `json:"excerpt"`
	ExcerptOfBytes    int    `json:"excerpt_of_bytes"`
}

type ReplyRequestedNotice struct {
	Kind           string `json:"kind"`
	MessageID      string `json:"message_id"`
	ChannelID      string `json:"channel_id"`
	ChannelName    string `json:"channel_name"`
	SenderMemberID string `json:"sender_member_id"`
	SenderLabel    string `json:"sender_label"`
	ReplyBy        string `json:"reply_by"`
	Excerpt        string `json:"excerpt"`
	TextBytes      int    `json:"text_bytes"`
}

type ReplyOverdueNotice struct {
	Kind               string  `json:"kind"`
	MessageID          string  `json:"message_id"`
	ChannelID          string  `json:"channel_id"`
	ChannelName        string  `json:"channel_name"`
	RecipientMemberID  string  `json:"recipient_member_id"`
	RecipientLabel     string  `json:"recipient_label"`
	ReplyBy            string  `json:"reply_by"`
	Excerpt            string  `json:"excerpt"`
	TextBytes          int     `json:"text_bytes"`
	Reminded           bool    `json:"reminded"`
	ReadState          string  `json:"read_state"`
	Presence           string  `json:"presence"`
	Paused             bool    `json:"paused"`
	ActivityStatus     string  `json:"activity_status"`
	ActivityReason     *Reason `json:"activity_reason"`
	ActivityObservedAt *string `json:"activity_observed_at"`
}

type InboxFilter struct {
	AfterSequence int64
	ChannelID     string
	Limit         int
}

type InboxCounts struct {
	UnreadTotal    int64
	UnreadPriority int64
	UnreadNotices  int64
}

// InboxPage lists unread items after a cursor, messages and notices merged
// in sequence order and then split by kind.
type InboxPage struct {
	Messages          []Message
	Notices           []Notice
	HasMore           bool
	NextAfterSequence int64
	Counts            InboxCounts
}

type SenderHint struct {
	MemberID string `json:"member_id"`
	Label    string `json:"label"`
}

// InboxSummary is the bounded unread summary shared by the wake-up frame,
// prompt hooks and status.
type InboxSummary struct {
	Counts      InboxCounts
	Senders     []SenderHint
	PriorityIDs []string
	More        bool
}

type AckItem struct {
	ID             string     `json:"id"`
	State          string     `json:"state"`
	SeenAt         *time.Time `json:"seen_at,omitempty"`
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
	ClosedReason   string     `json:"closed_reason,omitempty"`
}

func insertMailboxEntriesTx(ctx context.Context, tx *sql.Tx, messageID, channelID string, sequence int64, priority string, recipients []string) error {
	for _, recipientID := range recipients {
		if _, err := tx.ExecContext(ctx, `INSERT INTO mailbox_entries(
message_id, recipient_member_id, channel_id, sequence, priority, state) VALUES(?, ?, ?, ?, ?, 'unread')`,
			messageID, recipientID, channelID, sequence, priority); err != nil {
			return fmt.Errorf("insert mailbox entry: %w", err)
		}
	}
	return nil
}

// loadReadState returns nil for a message admitted before read tracking
// began: it has no entries ("not tracked").
func loadReadState(ctx context.Context, database queryer, messageID string) ([]ReadState, error) {
	rows, err := database.QueryContext(ctx, `SELECT recipient_member_id, state, acknowledged_at_us, closed_reason, closed_at_us, seen_at_us, replied_at_us, reply_state
FROM mailbox_entries WHERE message_id = ? ORDER BY recipient_member_id`, messageID)
	if err != nil {
		return nil, fmt.Errorf("load read state: %w", err)
	}
	defer rows.Close()
	var states []ReadState
	for rows.Next() {
		var state ReadState
		var acknowledged, closed, seen sql.NullInt64
		var reason, replyState sql.NullString
		var replied sql.NullInt64
		if err := rows.Scan(&state.MemberID, &state.State, &acknowledged, &reason, &closed, &seen, &replied, &replyState); err != nil {
			return nil, fmt.Errorf("scan read state: %w", err)
		}
		state.AcknowledgedAt = optionalMicro(acknowledged)
		state.SeenAt = optionalMicro(seen)
		state.ClosedReason = reason.String
		state.ClosedAt = optionalMicro(closed)
		state.RepliedAt = optionalMicro(replied)
		state.ReplyState = replyState.String
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load read state: %w", err)
	}
	return states, nil
}

func optionalMicro(value sql.NullInt64) *time.Time {
	if !value.Valid {
		return nil
	}
	at := fromUnixMicro(value.Int64)
	return &at
}

type inboxItem struct {
	sequence int64
	id       string
	notice   bool
}

// ListInbox returns the member's unread items. Reading never acknowledges.
func (r *Repository) ListInbox(ctx context.Context, memberID string, filter InboxFilter) (InboxPage, error) {
	if err := identity.Validate(memberID, "mem"); err != nil {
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

	var items []inboxItem
	query := `SELECT sequence, message_id FROM mailbox_entries
WHERE recipient_member_id = ? AND state = 'unread' AND sequence > ?`
	args := []any{memberID, filter.AfterSequence}
	if filter.ChannelID != "" {
		query += " AND channel_id = ?"
		args = append(args, filter.ChannelID)
	}
	query += " ORDER BY sequence LIMIT ?"
	args = append(args, filter.Limit+1)
	if items, err = appendInboxItems(ctx, tx, items, false, query, args...); err != nil {
		return InboxPage{}, err
	}
	if filter.ChannelID == "" {
		if items, err = appendInboxItems(ctx, tx, items, true, `SELECT sequence, notice_id FROM mailbox_notices
WHERE owner_member_id = ? AND state = 'unread' AND sequence > ? ORDER BY sequence LIMIT ?`,
			memberID, filter.AfterSequence, filter.Limit+1); err != nil {
			return InboxPage{}, err
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].sequence < items[j].sequence })
	page := InboxPage{NextAfterSequence: filter.AfterSequence}
	if len(items) > filter.Limit {
		page.HasMore = true
		items = items[:filter.Limit]
	}
	for _, item := range items {
		if item.notice {
			notice, err := loadNotice(ctx, tx, memberID, item.id)
			if err != nil {
				return InboxPage{}, err
			}
			page.Notices = append(page.Notices, notice)
		} else {
			message, err := loadMessage(ctx, tx, memberID, item.id, r.messageReadAfterEnvelope)
			if err != nil {
				return InboxPage{}, err
			}
			complete := len(message.ContentText) <= int(r.settings.Get().ExcerptBytes)
			message.Complete = &complete
			page.Messages = append(page.Messages, message)
		}
		page.NextAfterSequence = item.sequence
	}
	if page.Counts, err = inboxCounts(ctx, tx, memberID); err != nil {
		return InboxPage{}, err
	}
	return page, tx.Commit()
}

func appendInboxItems(ctx context.Context, tx *sql.Tx, items []inboxItem, notice bool, query string, args ...any) ([]inboxItem, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list inbox: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		item := inboxItem{notice: notice}
		if err := rows.Scan(&item.sequence, &item.id); err != nil {
			return nil, fmt.Errorf("scan inbox item: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func inboxCounts(ctx context.Context, database queryer, memberID string) (InboxCounts, error) {
	var counts InboxCounts
	if err := database.QueryRowContext(ctx, `SELECT
  (SELECT count(*) FROM mailbox_entries WHERE recipient_member_id = ?1 AND state = 'unread'),
  (SELECT count(*) FROM mailbox_entries WHERE recipient_member_id = ?1 AND state = 'unread' AND priority = 'urgent'),
  (SELECT count(*) FROM mailbox_notices WHERE owner_member_id = ?1 AND state = 'unread')`, memberID).Scan(
		&counts.UnreadTotal, &counts.UnreadPriority, &counts.UnreadNotices); err != nil {
		return InboxCounts{}, fmt.Errorf("count unread: %w", err)
	}
	counts.UnreadTotal += counts.UnreadNotices
	return counts, nil
}

// InboxSummary returns the counts and bounded hints. Notices count but are
// never sender or priority hints.
func (r *Repository) InboxSummary(ctx context.Context, memberID string) (InboxSummary, error) {
	if err := identity.Validate(memberID, "mem"); err != nil {
		return InboxSummary{}, fmt.Errorf("%w: invalid inbox member ID", ErrInvalidRequest)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return InboxSummary{}, err
	}
	defer tx.Rollback()
	summary, err := inboxSummaryTx(ctx, tx, memberID)
	if err != nil {
		return InboxSummary{}, err
	}
	return summary, tx.Commit()
}

func inboxSummaryTx(ctx context.Context, database queryer, memberID string) (InboxSummary, error) {
	var summary InboxSummary
	var err error
	if summary.Counts, err = inboxCounts(ctx, database, memberID); err != nil {
		return InboxSummary{}, err
	}
	rows, err := database.QueryContext(ctx, `SELECT m.sender_member_id, mem.display_name
FROM mailbox_entries e
JOIN messages m ON m.message_id = e.message_id
JOIN members mem ON mem.member_id = m.sender_member_id
WHERE e.recipient_member_id = ? AND e.state = 'unread'
GROUP BY m.sender_member_id ORDER BY min(e.sequence) LIMIT ?`, memberID, mailboxHintLimit+1)
	if err != nil {
		return InboxSummary{}, fmt.Errorf("summarize unread senders: %w", err)
	}
	for rows.Next() {
		var hint SenderHint
		if err := rows.Scan(&hint.MemberID, &hint.Label); err != nil {
			rows.Close()
			return InboxSummary{}, fmt.Errorf("scan unread sender: %w", err)
		}
		summary.Senders = append(summary.Senders, hint)
	}
	if err := rows.Close(); err != nil {
		return InboxSummary{}, err
	}
	if len(summary.Senders) > mailboxHintLimit {
		summary.Senders, summary.More = summary.Senders[:mailboxHintLimit], true
	}
	for index := range summary.Senders {
		label, err := memberLabel(ctx, database, summary.Senders[index].MemberID, summary.Senders[index].Label)
		if err != nil {
			return InboxSummary{}, err
		}
		summary.Senders[index].Label = label
	}
	rows, err = database.QueryContext(ctx, `SELECT message_id FROM mailbox_entries
WHERE recipient_member_id = ? AND state = 'unread' AND priority = 'urgent' ORDER BY sequence LIMIT ?`,
		memberID, mailboxHintLimit+1)
	if err != nil {
		return InboxSummary{}, fmt.Errorf("summarize unread priority: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return InboxSummary{}, fmt.Errorf("scan unread priority: %w", err)
		}
		summary.PriorityIDs = append(summary.PriorityIDs, id)
	}
	if err := rows.Close(); err != nil {
		return InboxSummary{}, err
	}
	if len(summary.PriorityIDs) > mailboxHintLimit {
		summary.PriorityIDs, summary.More = summary.PriorityIDs[:mailboxHintLimit], true
	}
	return summary, nil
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

func validateAcknowledgmentIDs(ids []string) ([]string, error) {
	if len(ids) == 0 || len(ids) > maxHistoryLimit {
		return nil, fmt.Errorf("%w: acknowledge between 1 and %d IDs", ErrInvalidRequest, maxHistoryLimit)
	}
	var distinct []string
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if identity.Validate(id, "msg") != nil && identity.Validate(id, "ntc") != nil {
			return nil, fmt.Errorf("%w: acknowledge accepts message and notice IDs", ErrInvalidRequest)
		}
		if !seen[id] {
			seen[id] = true
			distinct = append(distinct, id)
		}
	}
	return distinct, nil
}

// AcknowledgeInbox marks the caller's unread items acknowledged. Per-item
// outcomes never fail the call; a closed item is an explicit refusal.
// Acknowledgment is a drain finalizer: it settles state for content already read.
func (r *Repository) AcknowledgeInbox(ctx context.Context, actor Actor, memberID string, ids []string) ([]AckItem, error) {
	distinct, err := validateAcknowledgmentIDs(ids)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var items []AckItem
	err = r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		items = items[:0]
		member, err := r.authorizeMessageSender(ctx, tx, actor)
		if err != nil {
			return err
		}
		if member.ID != memberID {
			return ErrForbidden
		}
		now := r.now().UnixMicro()
		for _, id := range distinct {
			item, err := r.acknowledgeItemTx(ctx, tx, actor, memberID, id, now)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		r.queueBatchLocked(memberID)
		return nil
	})
	return items, err
}

func (r *Repository) acknowledgeItemTx(ctx context.Context, tx *sql.Tx, actor Actor, memberID, id string, now int64) (AckItem, error) {
	item := AckItem{ID: id}
	if strings.HasPrefix(id, "ntc_") {
		if _, err := tx.ExecContext(ctx, `UPDATE mailbox_notices SET state = 'acknowledged', acknowledged_at_us = ?
WHERE notice_id = ? AND owner_member_id = ? AND state = 'unread'`, now, id, memberID); err != nil {
			return AckItem{}, fmt.Errorf("acknowledge notice: %w", err)
		}
		var acknowledged sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT state, acknowledged_at_us FROM mailbox_notices
WHERE notice_id = ? AND owner_member_id = ?`, id, memberID).Scan(&item.State, &acknowledged)
		if errors.Is(err, sql.ErrNoRows) {
			return AckItem{ID: id, State: AckNotFound}, nil
		}
		if err != nil {
			return AckItem{}, fmt.Errorf("read acknowledged notice: %w", err)
		}
		item.AcknowledgedAt = optionalMicro(acknowledged)
		return item, nil
	}
	// Only set seen on a first acknowledgment; historical final entries stay
	// unknown. Do not update an already recorded timestamp (the first is final).
	if _, err := tx.ExecContext(ctx, `UPDATE mailbox_entries SET seen_at_us = ?
WHERE message_id = ? AND recipient_member_id = ? AND state = 'unread' AND seen_at_us IS NULL`, now, id, memberID); err != nil {
		return AckItem{}, fmt.Errorf("record acknowledged presentation: %w", err)
	}
	var acknowledgedBy any
	if actor.SessionID != "" {
		acknowledgedBy = actor.SessionID
	}
	result, err := tx.ExecContext(ctx, `UPDATE mailbox_entries SET state = 'acknowledged', acknowledged_at_us = ?, acknowledged_by_session_id = ?
WHERE message_id = ? AND recipient_member_id = ? AND state = 'unread'`, now, acknowledgedBy, id, memberID)
	if err != nil {
		return AckItem{}, fmt.Errorf("acknowledge entry: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return AckItem{}, err
	}
	var acknowledged, seen sql.NullInt64
	var reason sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT state, acknowledged_at_us, closed_reason, seen_at_us FROM mailbox_entries
WHERE message_id = ? AND recipient_member_id = ?`, id, memberID).Scan(&item.State, &acknowledged, &reason, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return AckItem{ID: id, State: AckNotFound}, nil
	}
	if err != nil {
		return AckItem{}, fmt.Errorf("read acknowledged entry: %w", err)
	}
	item.AcknowledgedAt = optionalMicro(acknowledged)
	item.SeenAt = optionalMicro(seen)
	item.ClosedReason = reason.String
	if changed == 1 {
		if err := r.appendEvent(ctx, tx, actor, "message.read_state.updated", "message", id, nil,
			readStateEventPayload(ReadState{MemberID: memberID, State: EntryAcknowledged, SeenAt: item.SeenAt, AcknowledgedAt: item.AcknowledgedAt})); err != nil {
			return AckItem{}, err
		}
	}
	return item, nil
}

func readStateEventPayload(state ReadState) map[string]any {
	payload := map[string]any{"member_id": state.MemberID, "state": state.State}
	if state.SeenAt != nil {
		payload["seen_at"] = state.SeenAt.UTC().Format(time.RFC3339Nano)
	}
	if state.AcknowledgedAt != nil {
		payload["acknowledged_at"] = state.AcknowledgedAt.UTC().Format(time.RFC3339Nano)
	}
	if state.ClosedReason != "" {
		payload["closed_reason"] = state.ClosedReason
	}
	if state.ClosedAt != nil {
		payload["closed_at"] = state.ClosedAt.UTC().Format(time.RFC3339Nano)
	}
	if state.RepliedAt != nil {
		payload["replied_at"] = state.RepliedAt.UTC().Format(time.RFC3339Nano)
	}
	if state.ReplyState != "" {
		payload["reply_state"] = state.ReplyState
	}
	return payload
}

// GetNotice reads one of the owner's notices in any state, also after the
// message it reports was purged.
func (r *Repository) GetNotice(ctx context.Context, memberID, noticeID string) (Notice, error) {
	if identity.Validate(memberID, "mem") != nil || identity.Validate(noticeID, "ntc") != nil {
		return Notice{}, ErrNotFound
	}
	return loadNotice(ctx, r.store.DB(), memberID, noticeID)
}

func loadNotice(ctx context.Context, database queryer, memberID, noticeID string) (Notice, error) {
	var notice Notice
	var body string
	var created int64
	var acknowledged sql.NullInt64
	err := database.QueryRowContext(ctx, `SELECT notice_id, owner_member_id, sequence, kind, body_json, state,
created_at_us, acknowledged_at_us FROM mailbox_notices WHERE notice_id = ? AND owner_member_id = ?`,
		noticeID, memberID).Scan(&notice.ID, &notice.OwnerMemberID, &notice.Sequence, &notice.Kind, &body,
		&notice.State, &created, &acknowledged)
	if errors.Is(err, sql.ErrNoRows) {
		return Notice{}, ErrNotFound
	}
	if err != nil {
		return Notice{}, fmt.Errorf("load notice: %w", err)
	}
	notice.Body = json.RawMessage(body)
	notice.CreatedAt = fromUnixMicro(created)
	notice.AcknowledgedAt = optionalMicro(acknowledged)
	return notice, nil
}

// closeEntriesTx closes every unread entry the selection names, with one
// delivery_closed notice to each entry's sender. It runs inside the caller's
// transaction, so closing, the notices and any purge commit together.
func (r *Repository) closeEntriesTx(ctx context.Context, tx *sql.Tx, actor Actor, reason, where string, args ...any) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT e.message_id, e.recipient_member_id, e.channel_id,
m.sender_member_id, m.content_text, c.name, mem.display_name, e.seen_at_us
FROM mailbox_entries e
JOIN messages m ON m.message_id = e.message_id
JOIN channels c ON c.channel_id = e.channel_id
JOIN members mem ON mem.member_id = e.recipient_member_id
WHERE e.state = 'unread' AND `+where+` ORDER BY e.sequence, e.recipient_member_id`, args...)
	if err != nil {
		return 0, fmt.Errorf("select entries to close: %w", err)
	}
	type closing struct {
		messageID, recipientID, channelID, senderID, text, channelName, recipientName string
		seen                                                                          sql.NullInt64
	}
	var selected []closing
	for rows.Next() {
		var value closing
		if err := rows.Scan(&value.messageID, &value.recipientID, &value.channelID, &value.senderID,
			&value.text, &value.channelName, &value.recipientName, &value.seen); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan entry to close: %w", err)
		}
		selected = append(selected, value)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	now := r.now().UnixMicro()
	closedAt := fromUnixMicro(now)
	for _, value := range selected {
		if _, err := tx.ExecContext(ctx, `UPDATE mailbox_entries SET state = 'closed', closed_reason = ?, closed_at_us = ?
WHERE message_id = ? AND recipient_member_id = ? AND state = 'unread'`, reason, now, value.messageID, value.recipientID); err != nil {
			return 0, fmt.Errorf("close mailbox entry: %w", err)
		}
		r.queueBatchLocked(value.recipientID)
		if err := r.appendEvent(ctx, tx, actor, "message.read_state.updated", "message", value.messageID, nil,
			readStateEventPayload(ReadState{MemberID: value.recipientID, State: EntryClosed, SeenAt: optionalMicro(value.seen), ClosedReason: reason, ClosedAt: &closedAt})); err != nil {
			return 0, err
		}
		if value.senderID == value.recipientID {
			continue
		}
		label, err := memberLabel(ctx, tx, value.recipientID, value.recipientName)
		if err != nil {
			return 0, err
		}
		excerpt := excerptText(value.text, int(r.settings.Get().ExcerptBytes))
		if err := r.createNoticeTx(ctx, tx, value.senderID, "delivery_closed:"+value.messageID+":"+value.recipientID,
			DeliveryClosedNotice{MessageID: value.messageID, ChannelID: value.channelID, ChannelName: value.channelName,
				RecipientMemberID: value.recipientID, RecipientLabel: label, ClosedReason: reason,
				Excerpt: excerpt, ExcerptOfBytes: len(value.text)}, now); err != nil {
			return 0, err
		}
	}
	return len(selected), nil
}

func (r *Repository) createNoticeTx(ctx context.Context, tx *sql.Tx, ownerID, identityKey string, body any, now int64) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM mailbox_notices WHERE identity_key = ?)", identityKey).Scan(&exists); err != nil {
		return fmt.Errorf("check notice identity: %w", err)
	}
	if exists {
		return nil
	}
	noticeID, err := r.generateID("ntc")
	if err != nil {
		return err
	}
	// The notice's sequence comes from a private event row the public event
	// filter drops and a channel purge never selects.
	if err := r.appendEvent(ctx, tx, Actor{}, "notice.created", "notice", noticeID, nil, nil); err != nil {
		return err
	}
	var sequence int64
	if err := tx.QueryRowContext(ctx, `SELECT sequence FROM durable_events
WHERE affected_entity_type = 'notice' AND affected_entity_id = ?`, noticeID).Scan(&sequence); err != nil {
		return fmt.Errorf("read notice sequence: %w", err)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode notice: %w", err)
	}
	kind := "delivery_closed"
	if strings.HasPrefix(identityKey, "reply_requested:") {
		kind = "reply_requested"
	}
	if strings.HasPrefix(identityKey, "reply_overdue:") {
		kind = "reply_overdue"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mailbox_notices(
notice_id, owner_member_id, sequence, kind, identity_key, body_json, state, created_at_us)
VALUES(?, ?, ?, ?, ?, ?, 'unread', ?)`, noticeID, ownerID, sequence, kind, identityKey, string(encoded), now); err != nil {
		return fmt.Errorf("insert notice: %w", err)
	}
	r.queueBatchLocked(ownerID)
	return nil
}

// excerptText cuts text to at most limit bytes on a rune boundary.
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

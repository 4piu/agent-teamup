package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

// RoomActionsQuery asks what one member did in the room within a time window:
// the messages it sent and the mailbox entries it acknowledged.
type RoomActionsQuery struct {
	MemberID string
	// FromUS and ToUS bound the window, inclusive, in Unix microseconds.
	FromUS, ToUS int64
	// Limit bounds each list; zero means the history default.
	Limit int
	// Cursor continues an earlier page; it is opaque to callers.
	Cursor string
}

// RoomActionSent is a message the member sent. SessionID is the logical
// session that sent it, or nil for a row written before sessions were
// recorded.
type RoomActionSent struct {
	MessageID        string
	ChannelID        string
	AcceptedSequence int64
	CreatedAt        time.Time
	SessionID        *string
}

// RoomActionAcknowledged is a mailbox entry the member acknowledged.
// SessionID is the session that acknowledged it, or nil for an older row.
type RoomActionAcknowledged struct {
	MessageID      string
	AcknowledgedAt time.Time
	SessionID      *string
}

// RoomActionsPage is one page of both lists. NextCursor is set exactly when
// either list has more rows in the window.
type RoomActionsPage struct {
	Sent         []RoomActionSent
	Acknowledged []RoomActionAcknowledged
	HasMore      bool
	NextCursor   string
}

// roomActionsCursor is the position reached in each list: the last sent
// message's accepted sequence, and the last acknowledgment's time and message.
type roomActionsCursor struct {
	sentSequence int64
	ackAtUS      int64
	ackMessageID string
}

const roomActionsCursorPrefix = "ra1."

func (cursor roomActionsCursor) encode() string {
	return fmt.Sprintf("%s%d.%d.%s", roomActionsCursorPrefix, cursor.sentSequence, cursor.ackAtUS, cursor.ackMessageID)
}

func parseRoomActionsCursor(value string) (roomActionsCursor, error) {
	var cursor roomActionsCursor
	if value == "" {
		return cursor, nil
	}
	parts := strings.Split(strings.TrimPrefix(value, roomActionsCursorPrefix), ".")
	if !strings.HasPrefix(value, roomActionsCursorPrefix) || len(parts) != 3 {
		return cursor, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	sent, sentErr := strconv.ParseInt(parts[0], 10, 64)
	ack, ackErr := strconv.ParseInt(parts[1], 10, 64)
	if sentErr != nil || ackErr != nil || sent < 0 || ack < 0 || (parts[2] != "" && identity.Validate(parts[2], "msg") != nil) {
		return cursor, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	return roomActionsCursor{sentSequence: sent, ackAtUS: ack, ackMessageID: parts[2]}, nil
}

// ListRoomActions returns what a member sent and acknowledged within a window,
// for an operator or an active coordinator. Each list is ordered and bounded by
// the history page limits; one cursor continues both.
func (r *Repository) ListRoomActions(ctx context.Context, actor Actor, query RoomActionsQuery) (RoomActionsPage, error) {
	if identity.Validate(query.MemberID, "mem") != nil {
		return RoomActionsPage{}, fmt.Errorf("%w: invalid member ID", ErrInvalidRequest)
	}
	if query.FromUS < 0 || query.ToUS < query.FromUS {
		return RoomActionsPage{}, fmt.Errorf("%w: the window needs 0 <= from_us <= to_us", ErrInvalidRequest)
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultHistoryLimit
	}
	if limit < 1 || limit > maxHistoryLimit {
		return RoomActionsPage{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidRequest, maxHistoryLimit)
	}
	cursor, err := parseRoomActionsCursor(query.Cursor)
	if err != nil {
		return RoomActionsPage{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RoomActionsPage{}, fmt.Errorf("begin room actions read: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck -- read-only transaction.
	if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
		return RoomActionsPage{}, err
	}
	if _, err := getMemberTx(ctx, tx, query.MemberID, ""); err != nil {
		return RoomActionsPage{}, err
	}
	page := RoomActionsPage{Sent: []RoomActionSent{}, Acknowledged: []RoomActionAcknowledged{}}
	next := cursor

	rows, err := tx.QueryContext(ctx, `SELECT message_id, channel_id, accepted_sequence, created_at_us, sender_session_id
FROM messages WHERE sender_member_id = ? AND created_at_us BETWEEN ? AND ? AND accepted_sequence > ?
ORDER BY accepted_sequence LIMIT ?`, query.MemberID, query.FromUS, query.ToUS, cursor.sentSequence, limit+1)
	if err != nil {
		return RoomActionsPage{}, fmt.Errorf("list sent room actions: %w", err)
	}
	for rows.Next() {
		var item RoomActionSent
		var created int64
		var sessionID sql.NullString
		if err := rows.Scan(&item.MessageID, &item.ChannelID, &item.AcceptedSequence, &created, &sessionID); err != nil {
			rows.Close()
			return RoomActionsPage{}, fmt.Errorf("scan sent room action: %w", err)
		}
		if len(page.Sent) == limit {
			page.HasMore = true
			continue
		}
		item.CreatedAt = fromUnixMicro(created)
		item.SessionID = optionalString(sessionID)
		page.Sent = append(page.Sent, item)
		next.sentSequence = item.AcceptedSequence
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return RoomActionsPage{}, fmt.Errorf("list sent room actions: %w", err)
	}

	rows, err = tx.QueryContext(ctx, `SELECT message_id, acknowledged_at_us, acknowledged_by_session_id
FROM mailbox_entries WHERE recipient_member_id = ? AND state = 'acknowledged'
AND acknowledged_at_us BETWEEN ? AND ?
AND (acknowledged_at_us > ? OR (acknowledged_at_us = ? AND message_id > ?))
ORDER BY acknowledged_at_us, message_id LIMIT ?`, query.MemberID, query.FromUS, query.ToUS,
		cursor.ackAtUS, cursor.ackAtUS, cursor.ackMessageID, limit+1)
	if err != nil {
		return RoomActionsPage{}, fmt.Errorf("list acknowledged room actions: %w", err)
	}
	for rows.Next() {
		var item RoomActionAcknowledged
		var acknowledged int64
		var sessionID sql.NullString
		if err := rows.Scan(&item.MessageID, &acknowledged, &sessionID); err != nil {
			rows.Close()
			return RoomActionsPage{}, fmt.Errorf("scan acknowledged room action: %w", err)
		}
		if len(page.Acknowledged) == limit {
			page.HasMore = true
			continue
		}
		item.AcknowledgedAt = fromUnixMicro(acknowledged)
		item.SessionID = optionalString(sessionID)
		page.Acknowledged = append(page.Acknowledged, item)
		next.ackAtUS, next.ackMessageID = acknowledged, item.MessageID
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return RoomActionsPage{}, fmt.Errorf("list acknowledged room actions: %w", err)
	}
	if page.HasMore {
		page.NextCursor = next.encode()
	}
	return page, nil
}

func optionalString(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}

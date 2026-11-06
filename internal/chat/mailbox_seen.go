package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

type SeenItem struct {
	ID     string
	State  string
	SeenAt *time.Time
}

// MarkInboxSeen records recipient-client selection for presentation. It does
// not turn a fetch into presentation.
func (r *Repository) MarkInboxSeen(ctx context.Context, actor Actor, memberID string, ids []string) ([]SeenItem, error) {
	if len(ids) == 0 || len(ids) > maxHistoryLimit {
		return nil, fmt.Errorf("%w: report seen for between 1 and %d IDs", ErrInvalidRequest, maxHistoryLimit)
	}
	var distinct []string
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		if identity.Validate(id, "msg") != nil {
			return nil, fmt.Errorf("%w: seen accepts message IDs only", ErrInvalidRequest)
		}
		if !known[id] {
			known[id] = true
			distinct = append(distinct, id)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var items []SeenItem
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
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
			item := SeenItem{ID: id, State: "not_found"}
			if err := readableMessage(ctx, tx, viewerFromActor(actor), id); errors.Is(err, ErrNotFound) {
				items = append(items, item)
				continue
			} else if err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, `UPDATE message_receipts SET seen_at_us=? WHERE message_id=? AND member_id=? AND seen_at_us IS NULL`, now, id, memberID)
			if err != nil {
				return fmt.Errorf("record presentation: %w", err)
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return err
			}
			var seen sql.NullInt64
			err = tx.QueryRowContext(ctx, `SELECT seen_at_us FROM message_receipts WHERE message_id=? AND member_id=?`, id, memberID).Scan(&seen)
			if err == nil {
				item.State = "seen"
				item.SeenAt = optionalMicro(seen)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if changed == 1 {
				if err := r.appendReadStateEventTx(ctx, tx, actor, id); err != nil {
					return err
				}
			}
			items = append(items, item)
		}
		return nil
	})
	return items, err
}

// MarkInboxSeenThrough marks the caller's readable unseen receipts through a
// captured inbox watermark. Selection, timestamps and event hints are atomic.
func (r *Repository) MarkInboxSeenThrough(ctx context.Context, actor Actor, memberID string, throughSequence int64, channelID string) (int64, error) {
	if throughSequence < 0 || (channelID != "" && identity.Validate(channelID, "chn") != nil) {
		return 0, fmt.Errorf("%w: invalid seen-through bound or channel", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int64
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		count = 0
		member, err := r.authorizeMessageSender(ctx, tx, actor)
		if err != nil {
			return err
		}
		if member.ID != memberID {
			return ErrForbidden
		}
		if channelID != "" {
			if _, err := readableChannel(ctx, tx, viewerFromActor(actor), channelID); err != nil {
				return err
			}
		}
		visible, args := readableChannelSQL("c", EventViewer{MemberID: memberID})
		query := `SELECT e.message_id FROM message_receipts e INDEXED BY message_receipts_unseen_channel
JOIN messages m ON m.message_id=e.message_id JOIN channels c ON c.channel_id=e.channel_id
WHERE e.member_id=? AND e.seen_at_us IS NULL AND e.accepted_sequence<=? AND ` + visible
		args = append([]any{memberID, throughSequence}, args...)
		if channelID != "" {
			query += " AND e.channel_id=?"
			args = append(args, channelID)
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("select unseen receipts: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		now := r.now().UnixMicro()
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE message_receipts SET seen_at_us=? WHERE member_id=? AND message_id=? AND seen_at_us IS NULL`, now, memberID, id); err != nil {
				return err
			}
			if err := r.appendReadStateEventTx(ctx, tx, actor, id); err != nil {
				return err
			}
			count++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

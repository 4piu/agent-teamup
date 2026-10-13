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
// not acknowledge, settle wake state, or turn a fetch into presentation.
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
			result, err := tx.ExecContext(ctx, `UPDATE mailbox_entries SET seen_at_us = ?
WHERE message_id = ? AND recipient_member_id = ? AND state = 'unread' AND seen_at_us IS NULL`, now, id, memberID)
			if err != nil {
				return fmt.Errorf("record presentation: %w", err)
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return err
			}
			item := SeenItem{ID: id}
			var seen sql.NullInt64
			err = tx.QueryRowContext(ctx, `SELECT state, seen_at_us FROM mailbox_entries
WHERE message_id = ? AND recipient_member_id = ?`, id, memberID).Scan(&item.State, &seen)
			if errors.Is(err, sql.ErrNoRows) {
				item.State = AckNotFound
			} else if err != nil {
				return fmt.Errorf("read presentation: %w", err)
			}
			item.SeenAt = optionalMicro(seen)
			if changed == 1 {
				if err := r.appendEvent(ctx, tx, actor, "message.read_state.updated", "message", id, nil,
					readStateEventPayload(ReadState{MemberID: memberID, State: item.State, SeenAt: item.SeenAt})); err != nil {
					return err
				}
			}
			items = append(items, item)
		}
		return nil
	})
	return items, err
}

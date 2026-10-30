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

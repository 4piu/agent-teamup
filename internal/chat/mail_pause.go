package chat

import (
	"context"
	"database/sql"
	"fmt"
)

// SetMailPaused is internal until P6 exposes Pause and Resume commands.
func (r *Repository) SetMailPaused(ctx context.Context, memberID string, paused bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := requireRecordAgent(ctx, tx, memberID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE agent_members SET mail_paused=? WHERE member_id=?`, paused, memberID)
		if err != nil {
			return fmt.Errorf("set mail pause: %w", err)
		}
		return requireOneRow(result)
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
	}
	return err
}

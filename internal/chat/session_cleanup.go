package chat

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/4piu/agent-teamup/internal/storage"
	"time"
)

// DeleteEndedSessionsAtStartup removes only terminal, unreferenced history.
// Crash-residue active rows are still reconciled by New before serving.
func DeleteEndedSessionsAtStartup(ctx context.Context, store *storage.Store) error {
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteEndedSessionRows(ctx, tx, nil); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Repository) SweepEndedSessions(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	defer r.sessions.PurgeEnded()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return err
	}
	cutoff := r.now().Add(-r.sessions.LeaseDuration())
	return r.withWrite(ctx, func(tx *sql.Tx) error { return deleteEndedSessionRows(ctx, tx, &cutoff) })
}

func deleteEndedSessionRows(ctx context.Context, tx *sql.Tx, cutoff *time.Time) error {
	query := `DELETE FROM logical_sessions WHERE status <> 'active'
 AND NOT EXISTS (SELECT 1 FROM messages WHERE sender_session_id = logical_sessions.session_id)
 AND NOT EXISTS (SELECT 1 FROM mailbox_entries WHERE acknowledged_by_session_id = logical_sessions.session_id)
 AND NOT EXISTS (SELECT 1 FROM deliveries WHERE executing_session_id = logical_sessions.session_id)
 AND NOT EXISTS (SELECT 1 FROM delivery_inputs WHERE owner_session_id = logical_sessions.session_id)
 AND NOT EXISTS (SELECT 1 FROM delivery_input_start_keys WHERE owner_session_id = logical_sessions.session_id)
 AND NOT EXISTS (SELECT 1 FROM agent_members WHERE current_session_id = logical_sessions.session_id)`
	var args []any
	if cutoff != nil {
		query += ` AND closed_at_us <= ?`
		args = append(args, cutoff.UnixMicro())
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("delete ended unreferenced sessions: %w", err)
	}
	return nil
}

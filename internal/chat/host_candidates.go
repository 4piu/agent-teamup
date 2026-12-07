package chat

import (
	"context"
	"database/sql"
)

// RequestHostCandidates appends host.candidates_requested for a connected host.
// It checks caller authorization before checking the host connection.
func (r *Repository) RequestHostCandidates(ctx context.Context, actor Actor, hostID, hostName string, connected bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := authorizeWorkerCommandTx(ctx, r, tx, actor); err != nil {
			return err
		}
		if !connected {
			return workerError(409, "host_not_connected", "The host "+hostName+" isn't connected.")
		}
		seq, err := r.appendEventSequence(ctx, tx, actor, "host.candidates_requested", "host", hostID, nil)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE durable_events SET target_service_id=? WHERE sequence=?`, hostID, seq)
		return err
	})
}

package storage

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/4piu/agent-teamup/internal/activity"
)

// ReadWorkHolds reads every durable hold kind in one read transaction, so the
// counts come from a single snapshot of the database.
func ReadWorkHolds(ctx context.Context, store *Store) (activity.HoldCounts, error) {
	var counts activity.HoldCounts
	tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return counts, fmt.Errorf("begin work-hold read: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck -- read-only transaction.
	err = tx.QueryRowContext(ctx, `SELECT
  (SELECT count(*) FROM delivery_inputs WHERE state = 'executing'),
  (SELECT count(*) FROM plugin_service_commands WHERE state = 'dispatched'),
  (SELECT count(*) FROM control_outbox WHERE consumed_at_us IS NULL),
  (SELECT count(*) FROM service_work_holds WHERE released_at_us IS NULL)`).Scan(
		&counts.DeliveryInput, &counts.CommandDispatch, &counts.ControlOutbox, &counts.ManagerWork)
	if err != nil {
		return activity.HoldCounts{}, fmt.Errorf("read work holds: %w", err)
	}
	return counts, nil
}

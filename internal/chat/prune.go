package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
)

// pruneInterval is how often a pruning pass runs, and so how long an event can
// outlive event_retention_ms (room.md R-6). pruneBatchRows bounds one write
// transaction, so a pass never holds the room write lock for long.
const (
	pruneInterval  = time.Hour
	pruneBatchRows = 1000
	// pruneYield is the pause between two batches, so waiting writers take the
	// room write lock between them.
	pruneYield = 2 * time.Millisecond
)

// ledgers are the request ledgers that expire after idempotency_ttl_ms (R-10),
// each with the column holding its age and the key that names one row.
var ledgers = []struct{ table, age, key string }{
	{"idempotency_records", "created_at_us", "idempotency_record_id"},
	{"consumed_channel_create_keys", "deleted_at_us", "project_id, actor_scope, idempotency_key"},
	{"bridge_message_idempotency", "created_at_us", "project_id, service_id, idempotency_key"},
	{"reaction_requests", "created_at_us", "rowid"},
	{"question_batch_requests", "created_at_us", "rowid"},
}

// StartPruning runs a pass now and then every pruneInterval until the room
// drains. The runtime calls it once the room is ready; a second call does
// nothing.
func (r *Repository) StartPruning() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pruneTimer == nil {
		r.schedulePruning(0)
	}
}

func (r *Repository) schedulePruning(delay time.Duration) {
	if r.drainRequested.Load() {
		return
	}
	r.pruneTimer = r.pruneAfter(delay, func() {
		if err := r.Prune(context.Background()); err != nil && !errors.Is(err, ErrServerStopping) {
			log.Printf("teamup: pruning pass: %v", err)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.schedulePruning(pruneInterval)
	})
}

// Prune is one pruning pass: it removes durable events older than
// event_retention_ms that every open stream has passed, then the expired
// request ledger rows. A failed transaction leaves its rows and ends the pass;
// the next pass retries.
func (r *Repository) Prune(ctx context.Context) error {
	for {
		more, err := r.pruneEventsBatch(ctx)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		time.Sleep(pruneYield)
	}
	for _, ledger := range ledgers {
		for {
			more, err := r.pruneLedgerBatch(ctx, ledger.table, ledger.age, ledger.key)
			if err != nil {
				return err
			}
			if !more {
				break
			}
			time.Sleep(pruneYield)
		}
	}
	return nil
}

// pruneEventsBatch removes up to pruneBatchRows events from the lowest stored
// sequence, wherever it sits against the floor, and raises the floor over them
// (room.md R-5, SCALEFLOOR B-1). The newest service.runtime.updated
// of each service stays. It reports whether more may qualify.
func (r *Repository) pruneEventsBatch(ctx context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff := r.clock.Now().Add(-time.Duration(r.settings.Get().EventRetentionMS) * time.Millisecond).UnixMicro()
	more := false
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		watermark, err := storage.ProjectSequenceWatermark(ctx, tx)
		if err != nil {
			return err
		}
		through := watermark
		if lowest, found := r.live.lowestPosition(); found && lowest < through {
			through = lowest
		}
		rows, err := tx.QueryContext(ctx, `SELECT sequence,committed_at_us FROM durable_events
WHERE sequence<=? ORDER BY sequence LIMIT ?`, through, pruneBatchRows)
		if err != nil {
			return fmt.Errorf("read events to prune: %w", err)
		}
		var top int64
		taken := 0
		for rows.Next() {
			var sequence, committed int64
			if err := rows.Scan(&sequence, &committed); err != nil {
				rows.Close()
				return err
			}
			if committed >= cutoff {
				break
			}
			top = sequence
			taken++
		}
		if err := closeRows(rows, "events to prune"); err != nil {
			return err
		}
		if taken == 0 {
			return nil
		}
		const keep = `NOT (event_type='service.runtime.updated' AND sequence=(
SELECT max(newest.sequence) FROM durable_events newest
WHERE newest.event_type='service.runtime.updated' AND newest.affected_entity_id=durable_events.affected_entity_id))`
		if _, err := tx.ExecContext(ctx, `DELETE FROM bridge_event_attribution WHERE event_sequence IN (
SELECT sequence FROM durable_events WHERE sequence<=? AND `+keep+`)`, top); err != nil {
			return fmt.Errorf("prune event attribution: %w", err)
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM durable_events WHERE sequence<=? AND `+keep, top)
		if err != nil {
			return fmt.Errorf("prune events: %w", err)
		}
		// A batch that only met kept events removed nothing and ends the pass.
		deleted, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("prune events: %w", err)
		}
		more = taken == pruneBatchRows && deleted > 0
		return storage.RaiseProjectSequenceFloor(ctx, tx, top)
	})
	return more, err
}

// pruneLedgerBatch deletes up to pruneBatchRows rows of one request ledger
// older than idempotency_ttl_ms (room.md R-10).
func (r *Repository) pruneLedgerBatch(ctx context.Context, table, age, key string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff := r.clock.Now().Add(-time.Duration(r.settings.Get().IdempotencyTTLMS) * time.Millisecond).UnixMicro()
	more := false
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %[1]s WHERE (%[3]s) IN (SELECT %[3]s FROM %[1]s WHERE %[2]s<? LIMIT ?)`, table, age, key), cutoff, pruneBatchRows)
		if err != nil {
			return fmt.Errorf("expire %s: %w", table, err)
		}
		n, err := result.RowsAffected()
		more = n == pruneBatchRows
		return err
	})
	return more, err
}

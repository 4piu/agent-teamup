package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

// ChannelDeleteGuard holds a bridge's own outbound admission fence across the
// core commit. Commit purges its private channel copies after core commits;
// Release drops the fence on either success or abort. A bridge must recover an
// interrupted, already-committed cleanup before resuming outbound work.
type ChannelDeleteGuard interface {
	Validate(context.Context) error
	Commit(context.Context) error
	Release()
}

// ChannelDeleteBarrier prepares the current bridge generation for deleting a
// channel. It receives the exact set of messages admitted before the core
// fence, along with the channel's last accepted sequence.
type ChannelDeleteBarrier func(context.Context, string, int64, []string) (ChannelDeleteGuard, error)

const channelDeleteWait = 2 * time.Second

// DeleteChannel removes one non-global channel and its Teamup-local history.
// Pending native work is fenced then removed; executing work must settle first.
// A non-nil barrier is required by the caller whenever a bridge can emit
// effects for this room. An error wrapping ErrChannelCleanupPending means the
// core deletion committed but the bridge's private cleanup needs recovery.
func (r *Repository) DeleteChannel(
	ctx context.Context, actor Actor, channelID string, expectedRevision int64,
	bridgeBarrier ChannelDeleteBarrier,
) error {
	if err := identity.Validate(channelID, "chn"); err != nil {
		return fmt.Errorf("%w: invalid channel ID", ErrInvalidRequest)
	}
	if expectedRevision < 1 {
		return fmt.Errorf("%w: expected revision must be positive", ErrInvalidRequest)
	}

	var removedDeliveryIDs []string
	r.mu.Lock()
	if _, present := r.deletingChannels[channelID]; present {
		r.mu.Unlock()
		return ErrChannelBusy
	}
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		channel, err := getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if channel.Global {
			return ErrGlobalChannel
		}
		if channel.Revision != expectedRevision {
			return ErrStaleRevision
		}
		return nil
	})
	if err != nil {
		r.mu.Unlock()
		return err
	}
	r.deletingChannels[channelID] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.deletingChannels, channelID)
		r.mu.Unlock()
	}()

	waitCtx, cancel := context.WithTimeout(ctx, channelDeleteWait)
	defer cancel()
	if err := r.waitChannelEffects(waitCtx, channelID); err != nil {
		return channelDeleteWaitError(ctx, err)
	}

	// No new message or native start can be admitted after the process-local
	// fence, so these IDs and the accepted watermark remain stable until commit.
	messageIDs, lastSequence, err := r.channelDeleteMessageSet(ctx, channelID)
	if err != nil {
		return err
	}
	var guard ChannelDeleteGuard
	if bridgeBarrier != nil {
		guard, err = bridgeBarrier(waitCtx, channelID, lastSequence, messageIDs)
		if err != nil {
			return channelDeleteWaitError(ctx, err)
		}
		if guard == nil {
			return fmt.Errorf("%w: bridge returned no deletion guard", ErrChannelBusy)
		}
		defer guard.Release()
	}

	r.mu.Lock()
	if guard != nil {
		if err := guard.Validate(waitCtx); err != nil {
			r.mu.Unlock()
			return channelDeleteWaitError(ctx, err)
		}
	}
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		channel, err := getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if channel.Global {
			return ErrGlobalChannel
		}
		if channel.Revision != expectedRevision {
			return ErrStaleRevision
		}
		var executing int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM deliveries d
JOIN messages m ON m.message_id = d.message_id
WHERE m.channel_id = ? AND d.state = 'executing'`, channelID).Scan(&executing); err != nil {
			return fmt.Errorf("recheck channel executions: %w", err)
		}
		if executing != 0 {
			return ErrChannelBusy
		}
		rows, err := tx.QueryContext(ctx, `SELECT d.delivery_id FROM deliveries d
JOIN messages m ON m.message_id = d.message_id WHERE m.channel_id = ?`, channelID)
		if err != nil {
			return fmt.Errorf("list channel delivery contracts: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			removedDeliveryIDs = append(removedDeliveryIDs, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := r.deleteChannelRowsTx(ctx, tx, channelID); err != nil {
			return err
		}
		if err := r.appendActivity(ctx, tx, actor, "channel.delete", "channel", channelID); err != nil {
			return err
		}
		return r.appendEvent(ctx, tx, actor, "channel.deleted", "channel", channelID, nil, nil)
	})
	if err == nil {
		// Contracts are obsolete only after the durable removal commits.
		for _, deliveryID := range removedDeliveryIDs {
			delete(r.executionContracts, deliveryID)
		}
	}
	r.mu.Unlock()
	if err != nil {
		return err
	}
	if guard != nil {
		if err := guard.Commit(ctx); err != nil {
			return fmt.Errorf("%w: %v", ErrChannelCleanupPending, err)
		}
	}
	return nil
}

func channelDeleteWaitError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrChannelBusy) {
		return ErrChannelBusy
	}
	return err
}

func (r *Repository) waitChannelEffects(ctx context.Context, channelID string) error {
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		r.mu.Lock()
		var count int
		err := r.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM deliveries d
JOIN messages m ON m.message_id = d.message_id
WHERE m.channel_id = ? AND d.state = 'executing'`, channelID).Scan(&count)
		r.mu.Unlock()
		if err != nil {
			return fmt.Errorf("count channel executions: %w", err)
		}
		if count == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.executionChanged:
		case <-poll.C:
		}
	}
}

func (r *Repository) channelDeleteMessageSet(ctx context.Context, channelID string) ([]string, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.store.DB().QueryContext(ctx,
		"SELECT message_id, accepted_sequence FROM messages WHERE channel_id = ? ORDER BY accepted_sequence", channelID)
	if err != nil {
		return nil, 0, fmt.Errorf("list channel delete messages: %w", err)
	}
	defer rows.Close()
	var ids []string
	var last int64
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &last); err != nil {
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	return ids, last, rows.Err()
}

func (r *Repository) deleteChannelRowsTx(ctx context.Context, tx *sql.Tx, channelID string) error {
	// Temporary target tables are transactional and removed before commit. They
	// keep the deletion set stable while FK-safe child-first statements run.
	statements := []string{
		`CREATE TEMP TABLE channel_delete_messages(id TEXT PRIMARY KEY) WITHOUT ROWID`,
		`CREATE TEMP TABLE channel_delete_deliveries(id TEXT PRIMARY KEY) WITHOUT ROWID`,
		`CREATE TEMP TABLE channel_delete_events(sequence INTEGER PRIMARY KEY)`,
		`INSERT INTO channel_delete_messages SELECT message_id FROM messages WHERE channel_id = ?`,
		`INSERT INTO channel_delete_deliveries SELECT delivery_id FROM deliveries WHERE message_id IN (SELECT id FROM channel_delete_messages)`,
		`INSERT INTO channel_delete_events SELECT sequence FROM durable_events
WHERE (affected_entity_type = 'channel' AND affected_entity_id = ?)
OR (affected_entity_type = 'message' AND affected_entity_id IN (SELECT id FROM channel_delete_messages))
OR (affected_entity_type = 'delivery' AND affected_entity_id IN (SELECT id FROM channel_delete_deliveries))`,
		`INSERT INTO consumed_channel_create_keys(project_id, actor_scope, idempotency_key, request_digest_sha256, deleted_at_us)
SELECT project_id, actor_scope, idempotency_key, request_digest_sha256, ?
FROM idempotency_records WHERE operation = 'channel.create' AND result_channel_id = ?`,
		`DELETE FROM idempotency_records WHERE result_channel_id = ?`,
		`DELETE FROM idempotency_records WHERE result_delivery_id IN (SELECT id FROM channel_delete_deliveries)`,
		`DELETE FROM idempotency_records WHERE result_message_id IN (SELECT id FROM channel_delete_messages)`,
		`DELETE FROM bridge_message_idempotency WHERE result_message_id IN (SELECT id FROM channel_delete_messages)`,
		`DELETE FROM message_bridge_sources WHERE message_id IN (SELECT id FROM channel_delete_messages)`,
		`DELETE FROM bridge_event_attribution WHERE event_sequence IN (SELECT sequence FROM channel_delete_events)`,
		`DELETE FROM bridge_activity_records WHERE target_id = ? OR target_id IN (SELECT id FROM channel_delete_messages) OR target_id IN (SELECT id FROM channel_delete_deliveries)`,
		`DELETE FROM activity_records WHERE target_id = ? OR target_id IN (SELECT id FROM channel_delete_messages) OR target_id IN (SELECT id FROM channel_delete_deliveries)`,
		`DELETE FROM delivery_creation_sequences WHERE delivery_id IN (SELECT id FROM channel_delete_deliveries)`,
		`UPDATE deliveries SET predecessor_delivery_id = NULL WHERE delivery_id IN (SELECT id FROM channel_delete_deliveries)`,
		`DELETE FROM deliveries WHERE delivery_id IN (SELECT id FROM channel_delete_deliveries)`,
		`DELETE FROM message_recipients WHERE message_id IN (SELECT id FROM channel_delete_messages)`,
		`UPDATE messages SET reply_to_message_id = NULL WHERE reply_to_message_id IN (SELECT id FROM channel_delete_messages)`,
		`DELETE FROM messages WHERE message_id IN (SELECT id FROM channel_delete_messages)`,
		`DELETE FROM channel_cohort_members WHERE channel_id = ?`,
		`DELETE FROM channel_instructions WHERE channel_id = ?`,
		`DELETE FROM durable_events WHERE sequence IN (SELECT sequence FROM channel_delete_events)`,
		`DELETE FROM channels WHERE channel_id = ?`,
		`DROP TABLE channel_delete_events`,
		`DROP TABLE channel_delete_deliveries`,
		`DROP TABLE channel_delete_messages`,
	}
	for index, statement := range statements {
		var args []any
		switch index {
		case 3, 5, 7, 21, 22, 24:
			args = []any{channelID}
		case 6:
			args = []any{r.now().UnixMicro(), channelID}
		case 13, 14:
			args = []any{channelID}
		}
		if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
			return fmt.Errorf("delete channel step %d: %w", index, err)
		}
	}
	return nil
}

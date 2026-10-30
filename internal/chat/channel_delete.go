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

	r.mu.Lock()
	if _, present := r.deletingChannels[channelID]; present {
		r.mu.Unlock()
		return ErrChannelBusy
	}
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := mutableChannel(ctx, tx, channelID); err != nil {
			return err
		}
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

	// No new message can be admitted after the process-local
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
		if err := mutableChannel(ctx, tx, channelID); err != nil {
			return err
		}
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
		// Closing, each sender's notice and the purge commit together, so a
		// crash leaves all of them or none.
		if _, err := r.closeEntriesTx(ctx, tx, actor, ClosedChannelDeleted, "e.channel_id = ?", channelID); err != nil {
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
	r.mu.Unlock()
	if err != nil {
		return err
	}
	// The channel's instruction file goes once the deletion has committed.
	if err := r.instructions.Write(ChannelInstructionFile(channelID), ""); err != nil {
		return fmt.Errorf("channel deleted, but its instruction file could not be removed: %w", err)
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
	now := r.now().UnixMicro()
	statements := []struct {
		query string
		args  []any
	}{
		{`CREATE TEMP TABLE channel_delete_messages(id TEXT PRIMARY KEY) WITHOUT ROWID`, nil},
		{`CREATE TEMP TABLE channel_delete_events(sequence INTEGER PRIMARY KEY)`, nil},
		{`INSERT INTO channel_delete_messages SELECT message_id FROM messages WHERE channel_id = ?`, []any{channelID}},
		{`INSERT INTO channel_delete_events SELECT sequence FROM durable_events
WHERE (affected_entity_type = 'channel' AND affected_entity_id = ?)
OR (affected_entity_type = 'message' AND affected_entity_id IN (SELECT id FROM channel_delete_messages))`, []any{channelID}},
		{`UPDATE project_sequence SET floor=max(floor,coalesce((SELECT max(sequence) FROM channel_delete_events),floor)) WHERE singleton=1`, nil},
		{`INSERT INTO consumed_channel_create_keys(project_id, actor_scope, idempotency_key, request_digest_sha256, deleted_at_us)
SELECT project_id, actor_scope, idempotency_key, request_digest_sha256, ?
FROM idempotency_records WHERE operation = 'channel.create' AND result_channel_id = ?`, []any{now, channelID}},
		{`DELETE FROM idempotency_records WHERE result_channel_id = ?`, []any{channelID}},
		{`DELETE FROM idempotency_records WHERE result_message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM bridge_message_idempotency WHERE result_message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM message_bridge_sources WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM bridge_event_attribution WHERE event_sequence IN (SELECT sequence FROM channel_delete_events)`, nil},
		{`DELETE FROM bridge_activity_records WHERE target_id = ? OR target_id IN (SELECT id FROM channel_delete_messages)`, []any{channelID}},
		{`DELETE FROM activity_records WHERE target_id = ? OR target_id IN (SELECT id FROM channel_delete_messages)`, []any{channelID}},
		// Every entry is closed or acknowledged by now; unread ones were closed
		// above, and the schema refuses to delete an unread entry.
		{`DELETE FROM mailbox_entries WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM message_recipients WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM message_attachments WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM message_reactions WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM message_reaction_state WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM reaction_requests WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		// Batches, their generated replies and their request ledger all belong
		// to the channel's messages; a later replay finds no message.
		{`DELETE FROM question_batch_requests WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM question_batches WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM message_mentions WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`UPDATE messages SET reply_to_message_id = NULL WHERE reply_to_message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM messages WHERE message_id IN (SELECT id FROM channel_delete_messages)`, nil},
		{`DELETE FROM channel_cohort_members WHERE channel_id = ?`, []any{channelID}},
		{`DELETE FROM channel_instructions WHERE channel_id = ?`, []any{channelID}},
		{`DELETE FROM durable_events WHERE sequence IN (SELECT sequence FROM channel_delete_events)`, nil},
		{`DELETE FROM channels WHERE channel_id = ?`, []any{channelID}},
		{`DROP TABLE channel_delete_events`, nil},
		{`DROP TABLE channel_delete_messages`, nil},
	}
	// The channel's attachment files are unlinked after the deletion commits.
	rows, err := tx.QueryContext(ctx, `SELECT attachment_id FROM message_attachments
WHERE message_id IN (SELECT message_id FROM messages WHERE channel_id = ?)`, channelID)
	if err != nil {
		return fmt.Errorf("list channel attachments: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("list channel attachments: %w", err)
		}
		r.pendingUnlinks = append(r.pendingUnlinks, r.attachmentPath(id))
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("list channel attachments: %w", err)
	}
	for index, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return fmt.Errorf("delete channel step %d: %w", index, err)
		}
	}
	return nil
}

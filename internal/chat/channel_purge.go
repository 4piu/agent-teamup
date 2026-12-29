package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
)

// The marker and the remaining rows are the entire recovery journal. A single
// worker serializes pending channels, but owns the room lock only for one batch.
func (r *Repository) resumeChannelDeletions(ctx context.Context) error {
	rows, err := r.store.DB().QueryContext(ctx, "SELECT channel_id FROM channel_deletions ORDER BY started_at_us,channel_id")
	if err != nil {
		return err
	}
	pending := false
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		log.Printf("Deleting channel %s: resumed.", id)
		pending = true
	}
	if err := closeRows(rows, "pending channel deletions"); err != nil {
		return err
	}
	if pending {
		r.mu.Lock()
		r.startChannelPurgeLocked()
		r.mu.Unlock()
	}
	return nil
}

func (r *Repository) startChannelPurgeLocked() {
	if r.channelPurgeDone != nil || r.drainRequested.Load() {
		return
	}
	done := make(chan struct{})
	r.channelPurgeDone = done
	ctx, cancel := context.WithCancel(context.Background())
	r.channelPurgeCancel = cancel
	go func() {
		defer cancel()
		defer func() {
			r.mu.Lock()
			if r.channelPurgeDone == done {
				r.channelPurgeDone = nil
				r.channelPurgeCancel = nil
			}
			close(done)
			r.mu.Unlock()
		}()
		for {
			r.mu.Lock()
			var id string
			err := r.store.DB().QueryRowContext(ctx, "SELECT channel_id FROM channel_deletions ORDER BY started_at_us,channel_id LIMIT 1").Scan(&id)
			// Clear the running flag while checking the empty queue under the same
			// lock as admission, so a new deletion cannot miss a wake-up.
			if errors.Is(err, sql.ErrNoRows) {
				r.channelPurgeDone = nil
				r.channelPurgeCancel = nil
				r.mu.Unlock()
				return
			}
			r.mu.Unlock()
			if err == nil {
				err = r.purgeChannel(ctx, id)
			}
			if err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrServerStopping) {
					log.Printf("Deleting channel %s: purge failed: %v", id, err)
				}
				return
			}
		}
	}()
}

// deleteBatch commits at most one bounded table change (or an event/floor
// change). Both the callback and the yield happen after releasing r.mu.
func (r *Repository) deleteBatch(ctx context.Context, table string, operation func(*sql.Tx) (int64, error)) (int64, error) {
	r.mu.Lock()
	var n int64
	err := r.withWrite(ctx, func(tx *sql.Tx) error { var err error; n, err = operation(tx); return err })
	r.mu.Unlock()
	if err != nil {
		return 0, err
	}
	if r.channelDeleteAfterBatch != nil {
		r.channelDeleteAfterBatch(table, n)
	}
	timer := time.NewTimer(pruneYield)
	defer timer.Stop()
	select {
	case <-timer.C:
		return n, nil
	case <-ctx.Done():
		return n, ctx.Err()
	}
}

func (r *Repository) deleteRows(ctx context.Context, table, key, where string, args []any) error {
	query := fmt.Sprintf("DELETE FROM %s WHERE (%s) IN (SELECT %s FROM %s WHERE %s LIMIT %d)", table, key, key, table, where, pruneBatchRows)
	for {
		n, err := r.deleteBatch(ctx, table, func(tx *sql.Tx) (int64, error) {
			result, err := tx.ExecContext(ctx, query, args...)
			if err != nil {
				return 0, err
			}
			return result.RowsAffected()
		})
		if err != nil {
			return fmt.Errorf("purge %s: %w", table, err)
		}
		if n < pruneBatchRows {
			return nil
		}
	}
}

func (r *Repository) updateDeleteReferences(ctx context.Context, where string, args []any) error {
	for {
		n, err := r.deleteBatch(ctx, "regarding", func(tx *sql.Tx) (int64, error) {
			result, err := tx.ExecContext(ctx, `UPDATE messages SET content_text=CAST(substr(CAST(content_text AS BLOB),1,regarding_excerpt_at)||'(deleted)' AS TEXT)
WHERE message_id IN (SELECT message_id FROM messages WHERE regarding_message_id IN (`+where+`)
AND content_text<>CAST(substr(CAST(content_text AS BLOB),1,regarding_excerpt_at)||'(deleted)' AS TEXT) LIMIT 1000)`, args...)
			if err != nil {
				return 0, err
			}
			return result.RowsAffected()
		})
		if err != nil {
			return err
		}
		if n < pruneBatchRows {
			break
		}
	}
	for {
		n, err := r.deleteBatch(ctx, "reply_to", func(tx *sql.Tx) (int64, error) {
			result, err := tx.ExecContext(ctx, `UPDATE messages SET reply_to_message_id=NULL,reply_to_sender_member_id=NULL WHERE message_id IN (
SELECT message_id FROM messages WHERE reply_to_message_id IN (`+where+`) LIMIT 1000)`, args...)
			if err != nil {
				return 0, err
			}
			return result.RowsAffected()
		})
		if err != nil {
			return err
		}
		if n < pruneBatchRows {
			return nil
		}
	}
}

func (r *Repository) deleteChannelEvents(ctx context.Context, where string, args []any) error {
	for {
		n, err := r.deleteBatch(ctx, "durable_events", func(tx *sql.Tx) (int64, error) {
			rows, err := tx.QueryContext(ctx, "SELECT sequence FROM durable_events WHERE "+where+" ORDER BY sequence LIMIT 1000", args...)
			if err != nil {
				return 0, err
			}
			var ids []any
			var top int64
			for rows.Next() {
				if err := rows.Scan(&top); err != nil {
					rows.Close()
					return 0, err
				}
				ids = append(ids, top)
			}
			if err := closeRows(rows, "channel events"); err != nil {
				return 0, err
			}
			if len(ids) == 0 {
				return 0, nil
			}
			marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
			if _, err := tx.ExecContext(ctx, "DELETE FROM bridge_event_attribution WHERE event_sequence IN ("+marks+")", ids...); err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM durable_events WHERE sequence IN ("+marks+")", ids...); err != nil {
				return 0, err
			}
			if err := storage.RaiseProjectSequenceFloor(ctx, tx, top); err != nil {
				return 0, err
			}
			return int64(len(ids)), nil
		})
		if err != nil {
			return err
		}
		if n < pruneBatchRows {
			return nil
		}
	}
}

func (r *Repository) purgeChannel(ctx context.Context, id string) error {
	if err := r.instructions.Write(ChannelInstructionFile(id), ""); err != nil {
		return err
	}
	started := time.Now()
	removed := int64(0)
	for {
		r.mu.Lock()
		rows, err := r.store.DB().QueryContext(ctx, "SELECT message_id FROM messages WHERE channel_id=? ORDER BY accepted_sequence LIMIT 1000", id)
		var args []any
		if err == nil {
			for rows.Next() {
				var message string
				if err = rows.Scan(&message); err != nil {
					break
				}
				args = append(args, message)
			}
			if closeErr := closeRows(rows, "channel message chunk"); err == nil {
				err = closeErr
			}
		}
		r.mu.Unlock()
		if err != nil {
			return err
		}
		if len(args) == 0 {
			break
		}
		ids := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
		if err := r.updateDeleteReferences(ctx, ids, args); err != nil {
			return err
		}
		if err := r.deleteRows(ctx, "message_bookmarks", "member_id,message_id", "message_id IN ("+ids+")", args); err != nil {
			return err
		}
		if err := r.deleteChannelEvents(ctx, "affected_entity_type='message' AND affected_entity_id IN ("+ids+")", args); err != nil {
			return err
		}
		// Each dependent table may have many rows per message. Its own LIMIT,
		// rather than just the size of the message chunk, bounds every statement.
		for _, item := range []struct{ table, key, column string }{
			{"idempotency_records", "idempotency_record_id", "result_message_id"},
			{"bridge_message_idempotency", "project_id,service_id,idempotency_key", "result_message_id"},
			{"message_bridge_sources", "message_id", "message_id"},
			{"bridge_activity_records", "activity_id", "target_id"},
			{"activity_records", "activity_id", "target_id"},
			{"message_receipts", "message_id,member_id", "message_id"},
			{"message_recipients", "message_id,recipient_member_id", "message_id"},
		} {
			if err := r.deleteRows(ctx, item.table, item.key, item.column+" IN ("+ids+")", args); err != nil {
				return err
			}
		}
		// Unlink only the attachments in this committed row batch, using the
		// repository's ordinary backup deferral.
		for {
			n, err := r.deleteBatch(ctx, "message_attachments", func(tx *sql.Tx) (int64, error) {
				rows, err := tx.QueryContext(ctx, "SELECT attachment_id FROM message_attachments WHERE message_id IN ("+ids+") LIMIT 1000", args...)
				if err != nil {
					return 0, err
				}
				var attachments []any
				for rows.Next() {
					var attachment string
					if err := rows.Scan(&attachment); err != nil {
						rows.Close()
						return 0, err
					}
					attachments = append(attachments, attachment)
					r.pendingUnlinks = append(r.pendingUnlinks, r.attachmentPath(attachment))
				}
				if err := closeRows(rows, "channel attachments"); err != nil {
					return 0, err
				}
				if len(attachments) == 0 {
					return 0, nil
				}
				marks := strings.TrimSuffix(strings.Repeat("?,", len(attachments)), ",")
				result, err := tx.ExecContext(ctx, "DELETE FROM message_attachments WHERE attachment_id IN ("+marks+")", attachments...)
				if err != nil {
					return 0, err
				}
				return result.RowsAffected()
			})
			if err != nil {
				return err
			}
			if n < pruneBatchRows {
				break
			}
		}
		for _, item := range []struct{ table, key string }{
			{"message_reactions", "message_id,member_id,emoji"},
			{"message_reaction_state", "message_id"},
			{"reaction_requests", "rowid"},
			{"question_batch_requests", "rowid"},
			{"question_batches", "message_id"},
			{"message_mentions", "message_id,position"},
			{"messages", "message_id"},
		} {
			if err := r.deleteRows(ctx, item.table, item.key, "message_id IN ("+ids+")", args); err != nil {
				return err
			}
		}
		removed += int64(len(args))
	}
	if err := r.deleteChannelEvents(ctx, "affected_entity_type='channel' AND affected_entity_id=? AND event_type<>'channel.deleted'", []any{id}); err != nil {
		return err
	}
	// Preserve consumed create keys, including retries made before physical purge.
	if _, err := r.deleteBatch(ctx, "consumed_channel_create_keys", func(tx *sql.Tx) (int64, error) {
		result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO consumed_channel_create_keys(project_id,actor_scope,idempotency_key,request_digest_sha256,deleted_at_us)
SELECT project_id,actor_scope,idempotency_key,request_digest_sha256,? FROM idempotency_records WHERE result_channel_id=? LIMIT 1000`, r.now().UnixMicro(), id)
		if err != nil {
			return 0, err
		}
		return result.RowsAffected()
	}); err != nil {
		return err
	}
	for _, item := range []struct{ table, key, where string }{
		{"idempotency_records", "idempotency_record_id", "result_channel_id=?"},
		{"bridge_activity_records", "activity_id", "target_id=?"},
		{"activity_records", "activity_id", "target_id=? AND action<>'channel.delete'"},
		{"channel_cohort_members", "channel_id,member_id", "channel_id=?"},
		{"channel_instructions", "channel_id", "channel_id=?"},
	} {
		if err := r.deleteRows(ctx, item.table, item.key, item.where, []any{id}); err != nil {
			return err
		}
	}
	n, err := r.deleteBatch(ctx, "channels", func(tx *sql.Tx) (int64, error) {
		if _, err := tx.ExecContext(ctx, "DELETE FROM channel_deletions WHERE channel_id=?", id); err != nil {
			return 0, err
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM channels WHERE channel_id=?", id)
		if err != nil {
			return 0, err
		}
		return result.RowsAffected()
	})
	if n == 1 {
		r.mu.Lock()
		if !r.drainRequested.Load() {
			r.scheduleReplyDeadline()
		}
		r.mu.Unlock()
		log.Printf("Deleting channel %s: done, %d messages removed in %d ms.", id, removed, time.Since(started).Milliseconds())
	}
	return err
}

package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var ErrChannelDeleteBusy = errors.New("Discord bridge has channel work that may already have started")

// PrepareChannelDelete records a recoverable cleanup intent. The caller must
// prevent new core sends and hold the bridge's outbound admission lock while
// this runs. Preparation does not mutate related work: if the core transaction
// aborts, an ordinary release leaves that channel's journal unchanged.
func (store *Store) PrepareChannelDelete(ctx context.Context, channelID string, lastSequence int64) error {
	if store == nil || store.db == nil || !channelIDPattern.MatchString(channelID) || lastSequence < 0 {
		return errors.New("valid open store, channel ID, and sequence are required")
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var executing, future int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM outbound_journal
WHERE channel_id = ? AND state = 'executing'`, channelID).Scan(&executing); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM interaction_journal
WHERE json_extract(request_json, '$.channel_id') = ? AND state = 'executing'`, channelID).Scan(&future); err != nil {
		return err
	}
	if executing != 0 || future != 0 {
		return ErrChannelDeleteBusy
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM outbound_journal
WHERE channel_id = ? AND accepted_sequence > ?`, channelID, lastSequence).Scan(&future); err != nil {
		return err
	}
	if future != 0 {
		return errors.New("Discord bridge has channel output beyond deletion boundary")
	}
	now := formatTime(time.Now().UTC())
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_delete_intents(channel_id, last_accepted_sequence, created_at)
VALUES(?, ?, ?) ON CONFLICT(channel_id) DO UPDATE SET
last_accepted_sequence = max(last_accepted_sequence, excluded.last_accepted_sequence)`, channelID, lastSequence, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (store *Store) ReleaseChannelDelete(ctx context.Context, channelID string) error {
	if store == nil || store.db == nil || !channelIDPattern.MatchString(channelID) {
		return errors.New("valid open store and channel ID are required")
	}
	_, err := store.db.ExecContext(ctx, `DELETE FROM channel_delete_intents WHERE channel_id = ?`, channelID)
	return err
}

// PurgeDeletedChannel cancels any still-pending effects by deleting their
// records, then removes every local message copy, including terminal outbound
// payloads and bridge-originated request bodies. Its intent gate prevents an
// unrelated caller from erasing a live channel's journal.
func (store *Store) PurgeDeletedChannel(ctx context.Context, channelID string) error {
	if store == nil || store.db == nil || !channelIDPattern.MatchString(channelID) {
		return errors.New("valid open store and channel ID are required")
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM channel_delete_intents WHERE channel_id = ?`, channelID).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM outbound_journal WHERE channel_id = ?`, channelID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM interaction_journal
WHERE json_extract(request_json, '$.channel_id') = ?`, channelID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_delete_tombstones(channel_id, deleted_at)
VALUES(?, ?) ON CONFLICT(channel_id) DO NOTHING`, channelID, formatTime(time.Now().UTC())); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM channel_delete_intents WHERE channel_id = ?`, channelID); err != nil {
		return err
	}
	return tx.Commit()
}

func (store *Store) ChannelDeleteIntents(ctx context.Context) ([]string, error) {
	if store == nil || store.db == nil {
		return nil, errors.New("store is closed")
	}
	rows, err := store.db.QueryContext(ctx, `SELECT channel_id FROM channel_delete_intents ORDER BY channel_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan channel deletion intent: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

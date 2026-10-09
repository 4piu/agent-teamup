package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RoomSettings is room policy that the room's own transactions read, so a
// policy change and the decision it governs are serialized.
type RoomSettings struct {
	AllowDismissedRejoin bool
	Revision             int64
	UpdatedAt            time.Time
}

// RoomSettings returns the room policy. Only the operator may read it.
func (r *Repository) RoomSettings(ctx context.Context, actor Actor) (RoomSettings, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var settings RoomSettings
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		var err error
		settings, err = readRoomSettingsTx(ctx, tx)
		return err
	})
	return settings, err
}

// UpdateRoomSettings changes the room policy at an expected revision. Turning
// rejoin off never affects members already admitted.
func (r *Repository) UpdateRoomSettings(ctx context.Context, actor Actor, expectedRevision int64, allowDismissedRejoin bool) (RoomSettings, error) {
	if expectedRevision < 1 {
		return RoomSettings{}, fmt.Errorf("%w: expected_revision must be at least 1", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var settings RoomSettings
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		updated, err := tx.ExecContext(ctx, `UPDATE room_settings
SET allow_dismissed_rejoin = ?, revision = revision + 1, updated_at_us = max(?, updated_at_us)
WHERE singleton = 1 AND revision = ?`, allowDismissedRejoin, r.now().UnixMicro(), expectedRevision)
		if err != nil {
			return fmt.Errorf("update room settings: %w", err)
		}
		if count, err := updated.RowsAffected(); err != nil {
			return err
		} else if count != 1 {
			return ErrStaleRevision
		}
		settings, err = readRoomSettingsTx(ctx, tx)
		if err != nil {
			return err
		}
		return r.appendEvent(ctx, tx, actor, "room.settings.updated", "room", r.store.ProjectID(), &settings.Revision,
			map[string]bool{"allow_dismissed_rejoin": settings.AllowDismissedRejoin})
	})
	return settings, err
}

func readRoomSettingsTx(ctx context.Context, tx *sql.Tx) (RoomSettings, error) {
	var settings RoomSettings
	var updatedAt int64
	err := tx.QueryRowContext(ctx, "SELECT allow_dismissed_rejoin, revision, updated_at_us FROM room_settings WHERE singleton = 1").
		Scan(&settings.AllowDismissedRejoin, &settings.Revision, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomSettings{}, fmt.Errorf("%w: room settings are missing", ErrInvariant)
	}
	if err != nil {
		return RoomSettings{}, fmt.Errorf("read room settings: %w", err)
	}
	settings.UpdatedAt = time.UnixMicro(updatedAt).UTC()
	return settings, nil
}

func allowDismissedRejoinTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	settings, err := readRoomSettingsTx(ctx, tx)
	return settings.AllowDismissedRejoin, err
}

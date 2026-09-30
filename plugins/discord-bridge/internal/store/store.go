// Package store owns the Discord bridge's private durable state. It imports no
// Teamup implementation package and never stores the Discord bot token.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const schemaVersion = 2

var projectIDPattern = regexp.MustCompile(`^prj_[0-9a-hjkmnp-tv-z]{26}$`)

type Store struct {
	db        *sql.DB
	projectID string
}

type SyncState struct {
	DurableCursor    int64
	MessageWatermark int64
	UpdatedAt        time.Time
}

// Open checks the already-created private directory, safely creates or opens
// its fixed database file, and applies ordered migrations transactionally.
func Open(ctx context.Context, stateDirectory, projectID string) (*Store, error) {
	if !projectIDPattern.MatchString(projectID) {
		return nil, errors.New("valid project ID is required")
	}
	if err := validatePrivateDirectory(stateDirectory); err != nil {
		return nil, fmt.Errorf("state directory: %w", err)
	}
	path := filepath.Join(stateDirectory, "discord-bridge.sqlite3")
	if err := prepareDatabaseFile(path); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys=ON; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL`); err != nil {
		db.Close()
		return nil, err
	}
	state := &Store{db: db, projectID: projectID}
	if err := state.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return state, nil
}

func (store *Store) Close() error {
	if store == nil || store.db == nil {
		return nil
	}
	return store.db.Close()
}

func (store *Store) migrate(ctx context.Context) error {
	var current int
	if err := store.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return err
	}
	if current > schemaVersion {
		return fmt.Errorf("state database schema %d is newer than supported schema %d", current, schemaVersion)
	}
	if current == 0 {
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `
CREATE TABLE bridge_identity (
  singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
  project_id TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL
) STRICT;
CREATE TABLE sync_state (
  singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
  durable_cursor INTEGER NOT NULL CHECK (durable_cursor >= 0),
  message_watermark INTEGER NOT NULL CHECK (message_watermark >= 0),
  updated_at TEXT NOT NULL,
  FOREIGN KEY (singleton) REFERENCES bridge_identity(singleton) ON DELETE CASCADE
) STRICT;
`); err != nil {
			return fmt.Errorf("apply state migration 1: %w", err)
		}
		now := formatTime(time.Now().UTC())
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO bridge_identity(singleton, project_id, created_at) VALUES(1, ?, ?)`, store.projectID, now); err != nil {
			return fmt.Errorf("initialize state identity: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sync_state(singleton, durable_cursor, message_watermark, updated_at) VALUES(1, 0, 0, ?)`, now); err != nil {
			return fmt.Errorf("initialize synchronization state: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version=1`); err != nil {
			return fmt.Errorf("record state migration 1: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		current = 1
	}
	if current == 1 {
		if err := store.migrateJournalV2(ctx); err != nil {
			return err
		}
		current = 2
	}
	// This unreleased journal shape changed without a compatibility migration.
	// Fail explicitly if a leftover development database still has the earlier
	// version-2 layout, rather than claiming readiness and failing on deletion.
	for _, query := range []string{
		`SELECT channel_id FROM outbound_journal LIMIT 0`,
		`SELECT channel_id FROM channel_delete_intents LIMIT 0`,
		`SELECT channel_id FROM channel_delete_tombstones LIMIT 0`,
	} {
		rows, err := store.db.QueryContext(ctx, query)
		if err != nil {
			return errors.New("Discord bridge journal uses an obsolete development schema; recreate its private state")
		}
		_ = rows.Close()
	}
	var recorded string
	if err := store.db.QueryRowContext(ctx, `SELECT project_id FROM bridge_identity WHERE singleton = 1`).Scan(&recorded); err != nil {
		return fmt.Errorf("read bridge state identity: %w", err)
	}
	if recorded != store.projectID {
		return errors.New("state database belongs to a different Teamup project")
	}
	if err := store.recoverInterruptedEffects(ctx); err != nil {
		return err
	}
	var integrity string
	if err := store.db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&integrity); err != nil || integrity != "ok" {
		return errors.New("state database integrity check failed")
	}
	return nil
}

func (store *Store) LoadSyncState(ctx context.Context) (SyncState, error) {
	if store == nil || store.db == nil {
		return SyncState{}, errors.New("store is closed")
	}
	var state SyncState
	var updated string
	if err := store.db.QueryRowContext(ctx, `SELECT durable_cursor, message_watermark, updated_at FROM sync_state WHERE singleton = 1`).
		Scan(&state.DurableCursor, &state.MessageWatermark, &updated); err != nil {
		return SyncState{}, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return SyncState{}, errors.New("stored sync timestamp is invalid")
	}
	state.UpdatedAt = parsed
	return state, nil
}

// SaveSyncState moves both recovery watermarks monotonically in one commit.
func (store *Store) SaveSyncState(ctx context.Context, durableCursor, messageWatermark int64) error {
	if store == nil || store.db == nil {
		return errors.New("store is closed")
	}
	if durableCursor < 0 || messageWatermark < 0 {
		return errors.New("sync watermarks cannot be negative")
	}
	result, err := store.db.ExecContext(ctx, `UPDATE sync_state
SET durable_cursor = ?, message_watermark = ?, updated_at = ?
WHERE singleton = 1 AND durable_cursor <= ? AND message_watermark <= ?`,
		durableCursor, messageWatermark, formatTime(time.Now().UTC()), durableCursor, messageWatermark)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return errors.New("sync watermark regression rejected")
	}
	return nil
}

func prepareDatabaseFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		file, createErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr != nil {
			return createErr
		}
		return file.Close()
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return errors.New("state database must be a regular file with mode 0600")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("state database must be owned by the effective user and not be a symlink")
	}
	return nil
}

func validatePrivateDirectory(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be canonical and absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errors.New("path contains a symlink or cannot be resolved")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0o700 || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("must be an effective-user-owned directory with mode 0700")
	}
	return nil
}

func formatTime(value time.Time) string { return value.Format(time.RFC3339Nano) }

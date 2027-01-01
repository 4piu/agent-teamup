// Package storage owns Teamup's project-scoped SQLite database.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	busyTimeoutMillis = 5_000
	maxOpenConns      = 8
)

var (
	ErrWrongProject      = errors.New("database belongs to a different project")
	ErrMigrationChecksum = errors.New("migration checksum mismatch")
	ErrDatabaseNewer     = errors.New("database schema is newer than this executable")
	ErrUnboundPopulated  = errors.New("database has application data but no project binding")
)

// Options exists primarily so migration behavior can be tested without
// replacing the migrations compiled into the executable.
type Options struct {
	Migrations    fs.FS
	Now           func() time.Time
	rebuildFaults *rebuildFaults
}

// Store is a project-bound SQLite database. All transactions begun through
// BeginWrite acquire SQLite's write reservation immediately.
type Store struct {
	db                *sql.DB
	projectID         string
	path              string
	closeOnce         sync.Once
	closeErr          error
	upgradeBackupPath string
}

// Open creates or opens path, applies embedded forward-only migrations, and
// binds the database to projectID.
func Open(projectID, path string) (*Store, error) {
	return OpenWithOptions(projectID, path, Options{})
}

// OpenWithOptions is Open with injectable migrations and clock.
func OpenWithOptions(projectID, path string, opts Options) (*Store, error) {
	if err := identity.Validate(projectID, "prj"); err != nil {
		return nil, fmt.Errorf("invalid project ID: %w", err)
	}
	if path == "" {
		return nil, errors.New("database path is required")
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	created, err := prepareDatabaseFile(absPath)
	if err != nil {
		return nil, err
	}

	migrationFS := opts.Migrations
	if migrationFS == nil {
		migrationFS = embeddedMigrations
	}
	pending, err := loadMigrations(migrationFS)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var backupPath string
	if !created {
		pending, backupPath, err = prepareRoomMigration(ctx, absPath, projectID, pending)
		if err != nil {
			return nil, err
		}
	}

	openError := func(err error) (*Store, error) {
		if backupPath != "" {
			err = &RoomUpgradeError{cause: err, backupPath: backupPath}
		}
		return nil, err
	}
	db, err := sql.Open(cachedDriverName, sqliteDSN(absPath))
	if err != nil {
		return openError(fmt.Errorf("open sqlite: %w", err))
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxOpenConns)
	store := &Store{db: db, projectID: projectID, path: absPath, upgradeBackupPath: backupPath}
	cleanup := func(err error) (*Store, error) {
		_ = db.Close()
		return openError(err)
	}
	if err := db.PingContext(ctx); err != nil {
		return cleanup(fmt.Errorf("connect sqlite: %w", err))
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	if err := applyMigrations(ctx, db, pending, now, opts.rebuildFaults); err != nil {
		return cleanup(err)
	}
	// WAL is persistent. Leave the previous journal mode alone until the
	// migration checks and backup have succeeded.
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		return cleanup(fmt.Errorf("enable SQLite WAL: %w", err))
	}
	if err := store.bindProject(ctx, now().UTC().UnixMicro()); err != nil {
		return cleanup(err)
	}
	return store, nil
}

// Inspect and copy through a read-only SQLite connection. Closing a writer
// after a refusal can checkpoint a WAL left by a crashed room process.
func prepareRoomMigration(ctx context.Context, path, projectID string, migrations []migration) ([]migration, string, error) {
	db, err := OpenSQLiteForInspection(ctx, path)
	if err != nil {
		return nil, "", fmt.Errorf("open sqlite for migration checks: %w", err)
	}
	defer db.Close()
	bound, err := verifyProjectBinding(ctx, db, projectID)
	if err != nil {
		return nil, "", err
	}
	pending, err := pendingMigrations(ctx, db, migrations)
	if err != nil || !bound || len(pending) == 0 {
		return pending, "", err
	}
	if err := createPreMigrationBackup(ctx, db, path, projectID); err != nil {
		return nil, "", &RoomUpgradeError{cause: fmt.Errorf("create pre-migration backup: %w", err)}
	}
	return pending, PreMigrationBackupPath(path), nil
}

// OpenSQLiteForInspection reads the committed state without checkpointing a
// WAL when the caller closes the connection. SQLite may first need to roll
// back a transaction interrupted in rollback-journal mode.
func OpenSQLiteForInspection(ctx context.Context, path string) (*sql.DB, error) {
	db, err := openSQLiteAndReadSchemaVersion(ctx, path, "ro")
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code() != sqlite3.SQLITE_READONLY_ROLLBACK {
		return db, err
	}

	recovery, err := openSQLiteAndReadSchemaVersion(ctx, path, "rw")
	if err != nil {
		return nil, fmt.Errorf("recover SQLite rollback journal: %w", err)
	}
	if err := recovery.Close(); err != nil {
		return nil, err
	}
	return openSQLiteAndReadSchemaVersion(ctx, path, "ro")
}

func openSQLiteAndReadSchemaVersion(ctx context.Context, path, mode string) (*sql.DB, error) {
	location := SQLiteFileURL(path)
	parameters := location.Query()
	parameters.Set("mode", mode)
	parameters.Set("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMillis))
	location.RawQuery = parameters.Encode()
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return nil, err
	}
	// Force a pager read so SQLite detects a hot journal before inspection.
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&version); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// UpgradeBackupPath is the backup written on this open, if it upgraded a room.
func (s *Store) UpgradeBackupPath() string { return s.upgradeBackupPath }

// RoomUpgradeError reports a failed room upgrade and its recovery point, if any.
type RoomUpgradeError struct {
	cause      error
	backupPath string
}

func (e *RoomUpgradeError) Error() string {
	if e.backupPath == "" {
		return fmt.Sprintf("Couldn't upgrade this project's chat database: %v. Nothing was changed.", e.cause)
	}
	return fmt.Sprintf("Couldn't upgrade this project's chat database: %v. Nothing was lost: a copy from before the upgrade is at %s.", e.cause, e.backupPath)
}

func (e *RoomUpgradeError) Unwrap() error { return e.cause }

// DB exposes the underlying pool to repositories in sibling internal
// packages. Callers should use BeginWrite for mutations.
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) ProjectID() string { return s.projectID }

func (s *Store) Path() string { return s.path }

// BeginWrite starts an immediate transaction. The DSN applies the immediate
// lock mode to every database/sql connection.
func (s *Store) BeginWrite(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin immediate write transaction: %w", err)
	}
	return tx, nil
}

// Close drains and closes the database pool. It is safe to call repeatedly.
func (s *Store) Close() error {
	s.closeOnce.Do(func() { s.closeErr = s.db.Close() })
	return s.closeErr
}

func verifyProjectBinding(ctx context.Context, db *sql.DB, projectID string) (bool, error) {
	var exists int
	if err := db.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'project_metadata'",
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("inspect project metadata: %w", err)
	}
	if exists == 0 {
		var tables int
		if err := db.QueryRowContext(ctx,
			"SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%'",
		).Scan(&tables); err != nil {
			return false, fmt.Errorf("inspect unbound database: %w", err)
		}
		if tables == 0 {
			return false, nil
		}
		return false, errors.New("existing database is missing project metadata")
	}
	var existing string
	err := db.QueryRowContext(ctx,
		"SELECT project_id FROM project_metadata WHERE singleton = 1",
	).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		// A crash or failed later migration can leave the initial schema committed
		// before the first project bind. Only an empty application schema may
		// safely resume that initialization path under a room ID.
		populated, inspectErr := hasUnboundApplicationRows(ctx, db)
		if inspectErr != nil {
			return false, inspectErr
		}
		if populated {
			return false, ErrUnboundPopulated
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read project metadata: %w", err)
	}
	if existing != projectID {
		return false, fmt.Errorf("%w: have %q, requested %q", ErrWrongProject, existing, projectID)
	}
	return true, nil
}

// hasUnboundApplicationRows inspects every application table, including
// tables added by later migrations. The message search index and its FTS5
// shadow tables, by their exact names, are derived from messages (inspected
// itself) and always hold FTS5's own configuration rows, so they are not
// application data. Migration records alone do not bind a
// room; application rows without the metadata singleton make it unsafe to
// adopt the database under any room ID.
func hasUnboundApplicationRows(ctx context.Context, db *sql.DB) (bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_schema
WHERE type = 'table' AND name NOT GLOB 'sqlite_*'
  AND name NOT IN ('project_metadata', 'schema_migrations', 'project_sequence')
  AND name NOT IN ('messages_fts', 'messages_fts_data', 'messages_fts_idx', 'messages_fts_docsize', 'messages_fts_config')`)
	if err != nil {
		return false, fmt.Errorf("inspect unbound application tables: %w", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return false, fmt.Errorf("inspect unbound application table: %w", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, fmt.Errorf("inspect unbound application tables: %w", err)
	}
	if err := rows.Close(); err != nil {
		return false, fmt.Errorf("close unbound table inspection: %w", err)
	}
	for _, name := range names {
		identifier := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		query := "SELECT EXISTS(SELECT 1 FROM main." + identifier + " LIMIT 1)"
		if name == "members" {
			query = "SELECT EXISTS(SELECT 1 FROM members WHERE kind <> 'system')"
		}
		var populated int
		if err := db.QueryRowContext(ctx, query).Scan(&populated); err != nil {
			return false, fmt.Errorf("inspect unbound application table %q: %w", name, err)
		}
		if populated != 0 {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) bindProject(ctx context.Context, createdAtUS int64) error {
	tx, err := s.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck -- commit below makes rollback harmless.

	var existing string
	err = tx.QueryRowContext(ctx,
		"SELECT project_id FROM project_metadata WHERE singleton = 1",
	).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err = tx.ExecContext(ctx,
			"INSERT INTO project_metadata(singleton, project_id, created_at_us) VALUES(1, ?, ?)",
			s.projectID, createdAtUS,
		); err != nil {
			return fmt.Errorf("bind project metadata: %w", err)
		}
	case err != nil:
		return fmt.Errorf("read project metadata: %w", err)
	case existing != s.projectID:
		return fmt.Errorf("%w: have %q, requested %q", ErrWrongProject, existing, s.projectID)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit project binding: %w", err)
	}
	return nil
}

// SQLiteFileURL encodes a local database path for the SQLite driver.
func SQLiteFileURL(path string) *url.URL {
	if runtime.GOOS == "windows" {
		path = "/" + filepath.ToSlash(path)
	}
	return &url.URL{Scheme: "file", Path: path}
}

func sqliteDSN(path string) string {
	u := SQLiteFileURL(path)
	q := u.Query()
	q.Set("_busy_timeout", fmt.Sprint(busyTimeoutMillis))
	q.Set("_defensive", "1")
	q.Set("_dqs", "0")
	q.Set("_foreign_keys", "on")
	q.Set("_synchronous", "full")
	q.Set("_txlock", "immediate")
	u.RawQuery = q.Encode()
	return u.String()
}

// Package storage owns Teamup's project-scoped SQLite database.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	busyTimeoutMillis = 5_000
	maxOpenConns      = 8
)

var (
	ErrWrongProject      = errors.New("database belongs to a different project")
	ErrMigrationChecksum = errors.New("migration checksum mismatch")
	ErrDatabaseNewer     = errors.New("database schema is newer than this executable")
	ErrLegacyFormat      = errors.New("existing project database uses an unsupported older format; no migration was performed")
	ErrUnboundPopulated  = errors.New("database has application data but no project binding")
)

// Options exists primarily so migration behavior can be tested without
// replacing the migrations compiled into the executable.
type Options struct {
	Migrations fs.FS
	Now        func() time.Time
	// RequireCurrentFormat prevents a production executable from silently
	// upgrading pre-C6 room state. Custom migration tests may leave this false.
	RequireCurrentFormat bool

	rebuildFaults *rebuildFaults
}

// Store is a project-bound SQLite database. All transactions begun through
// BeginWrite acquire SQLite's write reservation immediately.
type Store struct {
	db        *sql.DB
	projectID string
	path      string
	closeOnce sync.Once
	closeErr  error
}

// Open creates or opens path, applies embedded forward-only migrations, and
// binds the database to projectID.
func Open(projectID, path string) (*Store, error) {
	return OpenWithOptions(projectID, path, Options{RequireCurrentFormat: true})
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

	db, err := sql.Open("sqlite", sqliteDSN(absPath))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxOpenConns)

	store := &Store{db: db, projectID: projectID, path: absPath}
	cleanup := func(openErr error) (*Store, error) {
		_ = db.Close()
		return nil, openErr
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return cleanup(fmt.Errorf("connect sqlite: %w", err))
	}
	bound := false
	if !created {
		bound, err = verifyProjectBinding(ctx, db, projectID)
		if err != nil {
			return cleanup(err)
		}
	}

	migrationFS := opts.Migrations
	if migrationFS == nil {
		migrationFS = embeddedMigrations
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	var beforeMigration func(int, int) error
	if !created && bound {
		if opts.RequireCurrentFormat {
			migrations, loadErr := loadMigrations(migrationFS)
			if loadErr != nil {
				return cleanup(loadErr)
			}
			applied, readErr := readAppliedMigrations(ctx, db)
			if readErr != nil {
				return cleanup(readErr)
			}
			if len(applied) < len(migrations) {
				return cleanup(fmt.Errorf("%w: applied %d of %d migrations", ErrLegacyFormat, len(applied), len(migrations)))
			}
		}
		beforeMigration = func(_, _ int) error {
			if err := createPreMigrationBackup(ctx, db, absPath, projectID); err != nil {
				return fmt.Errorf("create pre-migration backup: %w", err)
			}
			return nil
		}
	}
	if err := applyMigrations(ctx, db, migrationFS, now, beforeMigration, opts.rebuildFaults); err != nil {
		return cleanup(err)
	}
	if err := store.bindProject(ctx, now().UTC().UnixMicro()); err != nil {
		return cleanup(err)
	}
	return store, nil
}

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
		if name == "room_settings" {
			// The default policy row is created at binding; only a changed
			// policy is application data.
			query = "SELECT EXISTS(SELECT 1 FROM room_settings WHERE revision > 1)"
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
	if err := ensureRoomSettingsTx(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit project binding: %w", err)
	}
	return nil
}

// ensureRoomSettingsTx creates the default room policy row for a bound
// project. Stores built from injected migration sets may lack the table.
func ensureRoomSettingsTx(ctx context.Context, tx *sql.Tx) error {
	var tables int
	if err := tx.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'room_settings'",
	).Scan(&tables); err != nil {
		return fmt.Errorf("inspect room settings: %w", err)
	}
	if tables == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO room_settings(singleton, allow_dismissed_rejoin, revision, updated_at_us)
SELECT 1, 0, 1, created_at_us FROM project_metadata
WHERE singleton = 1 AND NOT EXISTS (SELECT 1 FROM room_settings)`); err != nil {
		return fmt.Errorf("create room settings: %w", err)
	}
	return nil
}

func prepareDatabaseFile(path string) (bool, error) {
	directory := filepath.Dir(path)
	directoryWasMissing := false
	if _, err := os.Lstat(directory); errors.Is(err, os.ErrNotExist) {
		directoryWasMissing = true
	} else if err != nil {
		return false, fmt.Errorf("inspect database directory: %w", err)
	}
	if directoryWasMissing {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return false, fmt.Errorf("create database directory: %w", err)
		}
		// Mkdir honors the ambient umask. Ensure a newly created private root has
		// the selected mode rather than relying on process-global state.
		if err := os.Chmod(directory, 0o700); err != nil {
			return false, fmt.Errorf("secure database directory: %w", err)
		}
	}
	if err := validatePrivatePath(directory, true); err != nil {
		return false, fmt.Errorf("unsafe database directory: %w", err)
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		f, createErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr != nil {
			return false, fmt.Errorf("create database: %w", createErr)
		}
		if closeErr := f.Close(); closeErr != nil {
			return false, fmt.Errorf("close new database: %w", closeErr)
		}
		return true, nil
	case err != nil:
		return false, fmt.Errorf("inspect database: %w", err)
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("database path is not a regular file: %s", path)
	case info.Mode().Perm()&0o077 != 0:
		return false, fmt.Errorf("database path is group/world accessible: %s", path)
	case !ownedByEffectiveUser(info):
		return false, fmt.Errorf("database path is owned by another user: %s", path)
	default:
		return false, nil
	}
}

func validatePrivatePath(path string, wantDirectory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if wantDirectory && !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is group/world accessible", path)
	}
	if !ownedByEffectiveUser(info) {
		return fmt.Errorf("%s is owned by another user", path)
	}
	return nil
}

func ownedByEffectiveUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func sqliteDSN(path string) string {
	u := &url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Set("_busy_timeout", fmt.Sprint(busyTimeoutMillis))
	q.Set("_defensive", "1")
	q.Set("_dqs", "0")
	q.Set("_foreign_keys", "on")
	q.Set("_journal_mode", "wal")
	q.Set("_synchronous", "full")
	q.Set("_txlock", "immediate")
	u.RawQuery = q.Encode()
	return u.String()
}

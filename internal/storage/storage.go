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
	"sync"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	_ "modernc.org/sqlite"
)

const (
	busyTimeoutMillis = 5_000
	maxOpenConns      = 8
)

var (
	ErrWrongProject      = errors.New("database belongs to a different project")
	ErrMigrationChecksum = errors.New("migration checksum mismatch")
	ErrDatabaseNewer     = errors.New("database schema is newer than this executable")
)

// Options exists primarily so migration behavior can be tested without
// replacing the migrations compiled into the executable.
type Options struct {
	Migrations fs.FS
	Now        func() time.Time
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
	if err := prepareDatabaseFile(absPath); err != nil {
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

	migrationFS := opts.Migrations
	if migrationFS == nil {
		migrationFS = embeddedMigrations
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	if err := applyMigrations(ctx, db, migrationFS, now); err != nil {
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

func prepareDatabaseFile(path string) error {
	directory := filepath.Dir(path)
	directoryWasMissing := false
	if _, err := os.Lstat(directory); errors.Is(err, os.ErrNotExist) {
		directoryWasMissing = true
	} else if err != nil {
		return fmt.Errorf("inspect database directory: %w", err)
	}
	if directoryWasMissing {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return fmt.Errorf("create database directory: %w", err)
		}
		// Mkdir honors the ambient umask. Ensure a newly created private root has
		// the selected mode rather than relying on process-global state.
		if err := os.Chmod(directory, 0o700); err != nil {
			return fmt.Errorf("secure database directory: %w", err)
		}
	}
	if err := validatePrivatePath(directory, true); err != nil {
		return fmt.Errorf("unsafe database directory: %w", err)
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		f, createErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr != nil {
			return fmt.Errorf("create database: %w", createErr)
		}
		if closeErr := f.Close(); closeErr != nil {
			return fmt.Errorf("close new database: %w", closeErr)
		}
		return nil
	case err != nil:
		return fmt.Errorf("inspect database: %w", err)
	case !info.Mode().IsRegular():
		return fmt.Errorf("database path is not a regular file: %s", path)
	case info.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("database path is group/world accessible: %s", path)
	case !ownedByEffectiveUser(info):
		return fmt.Errorf("database path is owned by another user: %s", path)
	default:
		return nil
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

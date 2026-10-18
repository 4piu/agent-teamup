// Package store owns the session manager's private durable binding state.
// It deliberately imports no Teamup implementation package.
package store

import (
	"context"
	"database/sql"
	"errors"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

var (
	ErrNotFound        = errors.New("binding not found")
	ErrRevision        = errors.New("binding revision conflict")
	ErrReserved        = errors.New("binding mutation already reserved")
	ErrCommandConflict = errors.New("command replay conflicts with the recorded operation")
	ErrUnsafeState     = errors.New("binding state does not permit the operation")
	ErrAlreadyAcquired = errors.New("binding controller is already acquired")
	ErrIdentity        = errors.New("native conversation is already bound")
	ErrPhase           = errors.New("operation journal phase conflict")
	ErrWorkerRemoving  = errors.New("worker is being removed")
)

// removalFenced reports whether a binding is being or has been removed: no
// ordinary operation, claim, recovery or completion may make it managed
// again.
func removalFenced(b Binding) bool {
	return b.BindingState == "removing" || b.BindingState == "removed"
}

type Store struct {
	db                       *sql.DB
	projectID                string
	reservationRecoveryOnce  sync.Once
	reservationRecoveryErr   error
	workerLaunchRecoveryOnce sync.Once
	workerLaunchRecoveryErr  error
	// Optional test barrier after a terminal receipt commits and before its
	// transaction snapshot is returned to the caller.
	afterReceiptCommit func(string)
	// workNotifier wakes the reconciler after new reconciliation work
	// commits outside a command's terminal.
	workMu             sync.Mutex
	workNotifier       func()
	dispositionSupport func(adapterID, conversation string) bool
	turnRetention      int
}

// SetWorkNotifier registers the reconciler's wake for new due work.
func (s *Store) SetWorkNotifier(notify func()) {
	s.workMu.Lock()
	s.workNotifier = notify
	s.workMu.Unlock()
}

func (s *Store) notifyWork() {
	s.workMu.Lock()
	notify := s.workNotifier
	s.workMu.Unlock()
	if notify != nil {
		notify()
	}
}

func Open(ctx context.Context, path, projectID string) (*Store, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !projectIDPattern.MatchString(projectID) {
		return nil, errors.New("absolute state path and project ID are required")
	}
	parent := filepath.Dir(path)
	if err := validatePrivateDirectory(parent); err != nil {
		return nil, err
	}
	if err := prepareDatabaseFile(path); err != nil {
		return nil, err
	}
	if err := preflightManager(ctx, path, projectID); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", managerDSN(path, false))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, `PRAGMA foreign_keys=ON; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, projectID: projectID}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func validatePrivateDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 || info.Mode().Perm()&0o200 == 0 {
		return errors.New("state directory must be private, owned, writable, and not a symlink")
	}
	return nil
}

func prepareDatabaseFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		file, e := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if e != nil {
			return e
		}
		return file.Close()
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return errors.New("state database must be an owner-only regular file")
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

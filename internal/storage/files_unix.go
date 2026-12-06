//go:build !windows

package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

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

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func openSnapshotSyncFile(path string) (*os.File, error) { return os.Open(path) }

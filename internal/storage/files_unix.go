//go:build !windows

package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func prepareDatabaseFile(path string) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, fmt.Errorf("create database directory: %w", err)
	}
	info, err := os.Stat(path)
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
	default:
		return false, nil
	}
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

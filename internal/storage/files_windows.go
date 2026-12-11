package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func prepareDatabaseFile(path string) (bool, error) {
	if err := project.MakePrivateDirectoryIfAbsent(filepath.Dir(path)); err != nil {
		return false, fmt.Errorf("prepare database directory: %w", err)
	}
	file, err := project.OpenStateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.CREATE_NEW)
	if errors.Is(err, os.ErrExist) {
		info, err := os.Stat(path)
		if err == nil && !info.Mode().IsRegular() {
			err = fmt.Errorf("database path %s must be a regular file; move the current item aside", path)
		}
		return false, err
	}
	if err != nil {
		return false, err
	}
	return true, file.Close()
}

func syncDirectory(string) error { return nil }

func openSnapshotSyncFile(path string) (*os.File, error) { return os.OpenFile(path, os.O_RDWR, 0) }

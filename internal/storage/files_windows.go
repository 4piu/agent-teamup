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
	if err := project.MakePrivateDirectory(filepath.Dir(path)); err != nil {
		return false, fmt.Errorf("unsafe database directory: %w", err)
	}
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.CREATE_NEW, false)
	if errors.Is(err, os.ErrExist) {
		return false, project.CheckPrivatePath(path, false)
	}
	if err != nil {
		return false, err
	}
	return true, file.Close()
}

func validatePrivatePath(path string, directory bool) error {
	return project.CheckPrivatePath(path, directory)
}

func syncDirectory(string) error { return nil }

func openSnapshotSyncFile(path string) (*os.File, error) { return os.OpenFile(path, os.O_RDWR, 0) }

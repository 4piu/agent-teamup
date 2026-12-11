package projectbackup

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/storage"
	"golang.org/x/sys/windows"
)

func acquire(path string) (func(), error) {
	if err := project.MakePrivateDirectoryIfAbsent(filepath.Dir(path)); err != nil {
		return nil, err
	}
	file, err := project.OpenStateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
	if err != nil {
		return nil, err
	}
	if err := localruntime.LockFile(file, true, true); err != nil {
		file.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return func() { _ = localruntime.UnlockFile(file); _ = file.Close() }, nil
}

func makeBackupParent(path string, isDefault bool) error {
	if !isDefault {
		return os.MkdirAll(path, 0o700)
	}
	backups := filepath.Dir(path)
	teamup := filepath.Dir(backups)
	for _, dir := range []string{teamup, backups, path} {
		if err := project.MakePrivateDirectoryIfAbsent(dir); err != nil {
			return err
		}
	}
	return nil
}

func attachmentSnapshotDSN(path string) string {
	return storage.SQLiteFileURL(path).String() + "?mode=ro"
}

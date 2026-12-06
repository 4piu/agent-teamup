//go:build !windows

package projectbackup

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func acquire(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); _ = file.Close() }, nil
}

func makeBackupParent(path string, _ bool) error { return os.MkdirAll(path, 0o700) }

func attachmentSnapshotDSN(path string) string { return "file:" + path + "?mode=ro" }

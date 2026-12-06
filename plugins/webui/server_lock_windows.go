package webui

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"
)

const serverLockFile = "webui-server.lock"

func acquireServerLock(directory string) (func(), error) {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	release, err := lockWebUIFile(filepath.Join(directory, serverLockFile), windows.LOCKFILE_FAIL_IMMEDIATELY)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return nil, errServerRunning
	}
	return release, err
}

func lockWebUIFile(path string, flags uint32) (func(), error) {
	// Opening an existing lock file must work when the directory does not
	// permit new files. Windows may check that right even for OPEN_ALWAYS.
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		file, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	}
	if err != nil {
		return nil, err
	}
	handle := windows.Handle(file.Fd())
	var offset windows.Overlapped
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|flags, 0, 1, 0, &offset); err != nil {
		_ = file.Close()
		return nil, err
	}
	return sync.OnceFunc(func() {
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &offset)
		_ = file.Close()
	}), nil
}

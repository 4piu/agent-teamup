package webui

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"
)

const serverLockFile = "webui-server.lock"

func acquireServerLock(_, projectID string) (func(), error) {
	release, err := lockProjectFile(projectID, serverLockFile, windows.LOCKFILE_FAIL_IMMEDIATELY)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return nil, errServerRunning
	}
	return release, err
}

func projectLockDirectory(projectID string) (string, error) {
	if !validProjectID(projectID) {
		return "", errors.New("invalid project ID for Web UI locks")
	}
	base := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(base) {
		return "", errors.New("LOCALAPPDATA must name an absolute directory")
	}
	return filepath.Join(base, "Teamup", "locks", projectID), nil
}

func lockProjectFile(projectID, name string, flags uint32) (func(), error) {
	directory, err := projectLockDirectory(projectID)
	if err != nil {
		return nil, err
	}
	// The core prepares and validates the private directory before launch.
	file, err := os.OpenFile(filepath.Join(directory, name), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	handle := windows.Handle(file.Fd())
	// Match the core's byte range in internal/localruntime.LockFile.
	offset := windows.Overlapped{OffsetHigh: 0x7fffffff}
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|flags, 0, 1, 0, &offset); err != nil {
		_ = file.Close()
		return nil, err
	}
	return sync.OnceFunc(func() {
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &offset)
		_ = file.Close()
	}), nil
}

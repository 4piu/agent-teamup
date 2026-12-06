//go:build linux || darwin

package webui

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// serverLockFile is the Web UI server's process-lifetime lock, separate from
// the directory lock that config writes take briefly.
const serverLockFile = "webui-server.lock"

// acquireServerLock takes the project's Web UI server lock without waiting.
// The returned release holds the descriptor until called; process exit also
// releases it, so a crashed server never leaves the project locked.
func acquireServerLock(directory, _ string) (func(), error) {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(directory, serverLockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errServerRunning
		}
		return nil, err
	}
	// Once: a repeated release must not unlock a reused descriptor number.
	return sync.OnceFunc(func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		file.Close()
	}), nil
}

func validateProjectAfterServerLock(ClientBootstrap) error { return nil }

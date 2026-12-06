//go:build linux || darwin

package webui

import (
	"os"
	"syscall"
)

// lockDirectory holds an exclusive advisory lock on the config directory, so
// two Web UI processes for one project update config one at a time.
func lockDirectory(path, _ string) (func(), error) {
	directory, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(directory.Fd()), syscall.LOCK_EX); err != nil {
		directory.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(directory.Fd()), syscall.LOCK_UN)
		directory.Close()
	}, nil
}

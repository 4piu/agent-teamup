//go:build linux || darwin

package localruntime

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

const lockOperation = "flock"

func lockExclusive(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func lockBusy(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}

func unlockFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}

func openStableLock(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("local runtime: open lifecycle lock %q: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	closeOnError := func(err error) (*os.File, error) {
		file.Close()
		return nil, err
	}

	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return closeOnError(fmt.Errorf("local runtime: inspect lifecycle lock %q: %w", path, err))
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return closeOnError(fmt.Errorf("local runtime: lifecycle lock %q is not regular", path))
	}
	return file, nil
}

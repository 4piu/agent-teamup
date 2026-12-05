//go:build linux || darwin

package localruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"
)

const lockPollInterval = 10 * time.Millisecond

// LifecycleLock is an exclusively held, stable lifecycle.lock inode.
type LifecycleLock struct {
	mu       sync.Mutex
	file     *os.File
	path     string
	released bool
}

// AcquireLifecycleLock waits context-aware for an exclusive lifecycle lock.
// The lock file is permanent; releasing the lock never removes it.
func AcquireLifecycleLock(ctx context.Context, path string) (*LifecycleLock, error) {
	if ctx == nil {
		return nil, errors.New("local runtime: nil lock context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := openStableLock(path)
	if err != nil {
		return nil, err
	}

	for {
		if err := ctx.Err(); err != nil {
			file.Close()
			return nil, err
		}
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &LifecycleLock{file: file, path: path}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			file.Close()
			return nil, fmt.Errorf("local runtime: flock %q: %w", path, err)
		}

		timer := time.NewTimer(lockPollInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			file.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// TryAcquireLifecycleLock takes the same permanent lock as launcher operations,
// returning immediately if another open file description holds it.
func TryAcquireLifecycleLock(path string) (*LifecycleLock, error) {
	file, err := openStableLock(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, err
	}
	return &LifecycleLock{file: file, path: path}, nil
}

func openStableLock(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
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
	if stat.Uid != uint32(os.Geteuid()) {
		return closeOnError(fmt.Errorf("local runtime: lifecycle lock %q has wrong owner", path))
	}
	if stat.Mode&0o077 != 0 {
		return closeOnError(fmt.Errorf("local runtime: lifecycle lock %q has unsafe mode %04o", path, stat.Mode&0o777))
	}
	if stat.Mode&0o777 != 0o600 {
		if err := syscall.Fchmod(fd, 0o600); err != nil {
			return closeOnError(fmt.Errorf("local runtime: chmod lifecycle lock %q: %w", path, err))
		}
	}
	return file, nil
}

// Release unlocks and closes the lock handle. It is idempotent.
func (lock *LifecycleLock) Release() error {
	if lock == nil {
		return nil
	}
	lock.mu.Lock()
	defer lock.mu.Unlock()
	if lock.released {
		return nil
	}
	lock.released = true
	unlockErr := syscall.Flock(int(lock.file.Fd()), syscall.LOCK_UN)
	closeErr := lock.file.Close()
	return errors.Join(unlockErr, closeErr)
}

func (lock *LifecycleLock) held() bool {
	if lock == nil {
		return false
	}
	lock.mu.Lock()
	defer lock.mu.Unlock()
	return !lock.released && lock.file != nil
}

package localruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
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
		err = lockExclusive(file)
		if err == nil {
			return &LifecycleLock{file: file, path: path}, nil
		}
		if !lockBusy(err) {
			file.Close()
			return nil, fmt.Errorf("local runtime: %s %q: %w", lockOperation, path, err)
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
	if err := lockExclusive(file); err != nil {
		file.Close()
		return nil, err
	}
	return &LifecycleLock{file: file, path: path}, nil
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
	unlockErr := unlockFile(lock.file)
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

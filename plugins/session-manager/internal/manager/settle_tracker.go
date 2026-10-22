package manager

import (
	"context"
	"sync"
)

// settleTracker owns the manager's post-acquire turn-log reconcile. It admits one at a time under its lock, cancels them
// all on close, and lets the closer wait for them within its own bound; once closed it admits no more.
type settleTracker struct {
	mu      sync.Mutex
	closing bool
	ctx     context.Context
	cancel  context.CancelFunc
	group   sync.WaitGroup
	active  int
}

func (tracker *settleTracker) initLocked() {
	if tracker.ctx == nil {
		tracker.ctx, tracker.cancel = context.WithCancel(context.Background())
	}
}

// start runs work on its own goroutine, with a context that close cancels, unless the tracker is already closed. The
// admission is synchronous: when start returns true the work is already counted.
func (tracker *settleTracker) start(work func(context.Context)) bool {
	tracker.mu.Lock()
	if tracker.closing {
		tracker.mu.Unlock()
		return false
	}
	tracker.initLocked()
	base := tracker.ctx
	tracker.group.Add(1)
	tracker.active++
	tracker.mu.Unlock()
	go func() {
		defer func() {
			tracker.mu.Lock()
			tracker.active--
			tracker.mu.Unlock()
			tracker.group.Done()
		}()
		work(base)
	}()
	return true
}

// close stops admitting work, cancels what is running, then waits for it, giving up when ctx ends.
func (tracker *settleTracker) close(ctx context.Context) error {
	tracker.mu.Lock()
	tracker.closing = true
	tracker.initLocked()
	tracker.cancel()
	tracker.mu.Unlock()
	done := make(chan struct{})
	go func() {
		tracker.group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// running is how much admitted work has not finished.
func (tracker *settleTracker) running() int {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	return tracker.active
}

// waitBackground waits for the work admitted so far, without closing. Tests use it to let a started reconcile finish before
// they install their own readers.
func (manager *NativeManager) waitBackground() { manager.settles.group.Wait() }

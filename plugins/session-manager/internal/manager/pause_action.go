package manager

import "context"

type pauseActionLock struct {
	held  chan struct{}
	users int
}

// Pause release and Stop share one native target, but only within a binding.
// Count waiters so a cancelled request cannot leave a permanent lock entry.
func (manager *NativeManager) lockPauseAction(ctx context.Context, bindingID string) (func(), error) {
	manager.mu.Lock()
	if manager.pauseActions == nil {
		manager.pauseActions = make(map[string]*pauseActionLock)
	}
	lock := manager.pauseActions[bindingID]
	if lock == nil {
		lock = &pauseActionLock{held: make(chan struct{}, 1)}
		manager.pauseActions[bindingID] = lock
	}
	lock.users++
	manager.mu.Unlock()
	drop := func() {
		manager.mu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(manager.pauseActions, bindingID)
		}
		manager.mu.Unlock()
	}
	select {
	case lock.held <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-lock.held
			drop()
			return nil, err
		}
		return func() { <-lock.held; drop() }, nil
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
}

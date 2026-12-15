package nativeprocess

import "context"

// WaitForCleanup runs cleanup and waits for it until ctx is done. Cleanup
// continues on cancellation so it can still terminate and reap the process.
func WaitForCleanup(ctx context.Context, cleanup func()) {
	if ctx.Done() == nil {
		cleanup()
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		cleanup()
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

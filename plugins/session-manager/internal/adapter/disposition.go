package adapter

import "context"

// CloseTemporaryServer passes the operation's deadline to cleanup. If
// termination still needs to reap the process at that deadline, let it finish
// without holding up the disposition result.
func CloseTemporaryServer(ctx context.Context, closeServer func(context.Context) error) {
	if ctx.Done() == nil {
		_ = closeServer(ctx)
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = closeServer(ctx)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

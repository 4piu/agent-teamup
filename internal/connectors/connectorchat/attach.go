package connectorchat

import (
	"context"
	"time"
)

// AttachWhenRunning is an owner's startup attachment before any room exists.
// It attaches with passive intent, so it never starts the server. While the
// attempt fails it waits interval() and tries again, so a connector started
// while the room is down attaches once the room comes back. It stops on
// success, on a final error (a refusal that only an explicit join can change),
// or when ctx ends.
func AttachWhenRunning(ctx context.Context, attach func(context.Context) error, final func(error) bool, interval func() time.Duration) error {
	ctx = Passive(ctx)
	for {
		err := attach(ctx)
		if err == nil || final(err) || ctx.Err() != nil {
			return err
		}
		timer := time.NewTimer(interval())
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

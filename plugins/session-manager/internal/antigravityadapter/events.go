package antigravityadapter

import (
	"context"
	"sync"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// Native callbacks enqueue observations without waiting for the actor. In
// particular, Land runs inside that actor: waiting for it to receive Busy
// would deadlock once a buffered channel filled during another native call.
// The relay preserves order, owns no worker state and ends with the process.
func nativeEvents(ctx context.Context) (<-chan adapter.Event, func(adapter.Event), <-chan struct{}) {
	out, wake, done := make(chan adapter.Event), make(chan struct{}, 1), make(chan struct{})
	var mu sync.Mutex
	var queue []adapter.Event
	publish := func(e adapter.Event) {
		mu.Lock()
		if ctx.Err() == nil {
			queue = append(queue, e)
		}
		mu.Unlock()
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(done)
		for {
			mu.Lock()
			var e adapter.Event
			ready := len(queue) > 0
			if ready {
				e = queue[0]
				queue[0] = adapter.Event{}
				queue = queue[1:]
			}
			mu.Unlock()
			if ready {
				select {
				case out <- e:
				case <-ctx.Done():
					return
				}
			} else {
				select {
				case <-wake:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, publish, done
}

package connectorchat

import (
	"context"
	"sync"
)

// BindingMutex serializes attachment state while allowing a foreground call
// to stop waiting for an attachment owned by another call. Its zero value works.
type BindingMutex struct {
	once sync.Once
	held chan struct{}
}

func (m *BindingMutex) Lock()   { _ = m.LockContext(context.Background()) }
func (m *BindingMutex) Unlock() { <-m.held }
func (m *BindingMutex) LockContext(ctx context.Context) error {
	m.once.Do(func() { m.held = make(chan struct{}, 1) })
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.held <- struct{}{}:
		if err := ctx.Err(); err != nil {
			m.Unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// AttachWithContext cancels an unfinished factory when the call ends. Once
// the factory succeeds, only lifetime controls the returned room: cancelling
// the completed tool call must not retire an established attachment.
func AttachWithContext[T any](call, lifetime context.Context, factory func(context.Context) (T, error)) (T, error) {
	if err := call.Err(); err != nil {
		var zero T
		return zero, err
	}
	ctx, cancel := context.WithCancel(lifetime)
	stop := context.AfterFunc(call, cancel)
	value, err := factory(ctx)
	stop()
	if callErr := call.Err(); callErr != nil {
		cancel()
		var zero T
		return zero, callErr
	}
	if err != nil {
		cancel()
	}
	return value, err
}

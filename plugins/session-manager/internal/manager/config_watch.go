package manager

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// ConfigEvents is the room's durable event stream, as the manager reads it.
type ConfigEvents interface {
	WatchEvents(ctx context.Context, after int64, handle func(teamup.Event), progress func(cursor int64)) (int64, error)
}

// defaultConfigWait is how long a Create waits for the event stream to reach
// its command before it fails rather than guess.
const defaultConfigWait = 5 * time.Second

// configWatchState is what the watcher has confirmed. cursor is the highest
// room event sequence it has fully handled; notApplied is why the latest
// configuration could not be applied, if it could not.
type configWatchState struct {
	mu         sync.Mutex
	watching   bool
	cursor     int64
	notApplied error
	changed    chan struct{}
}

func (state *configWatchState) update(change func()) {
	state.mu.Lock()
	change()
	if state.changed != nil {
		close(state.changed)
	}
	state.changed = make(chan struct{})
	state.mu.Unlock()
}

func (manager *NativeManager) configCursor() int64 {
	manager.watch.mu.Lock()
	defer manager.watch.mu.Unlock()
	return manager.watch.cursor
}

func (manager *NativeManager) configNotApplied() error {
	manager.watch.mu.Lock()
	defer manager.watch.mu.Unlock()
	return manager.watch.notApplied
}

// applyConfig reads the room's current configuration and applies it, and
// records whether that worked.
func (manager *NativeManager) applyConfig(ctx context.Context) error {
	err := manager.refreshTemplates(ctx)
	manager.watch.update(func() { manager.watch.notApplied = err })
	return err
}

// WatchConfig keeps the named templates and plugin settings current from the
// config.changed events the room addresses to this service, until ctx ends. It
// reconnects from the cursor it reached and refreshes after every break, so a
// change made while it was away is not missed. It returns at once when the room
// offers no configuration.
func (manager *NativeManager) WatchConfig(ctx context.Context, events ConfigEvents) error {
	manager.serviceMu.RLock()
	client := manager.serviceContexts
	manager.serviceMu.RUnlock()
	if client == nil || events == nil {
		return errors.New("configuration watching needs the service context client and the event stream")
	}
	current, err := client.ServiceContext(ctx)
	if err != nil {
		return err
	}
	if current.Config == nil {
		return nil
	}
	own, cursor := current.ServiceID, current.Config.Sequence
	_ = manager.applyConfig(ctx)
	manager.watch.update(func() { manager.watch.watching, manager.watch.cursor = true, cursor })
	defer manager.watch.update(func() { manager.watch.watching = false })
	backoff := manager.watchBackoff
	if backoff == nil {
		backoff = func(attempt int) time.Duration { return min(time.Duration(attempt)*time.Second, 30*time.Second) }
	}
	for attempt := 0; ctx.Err() == nil; {
		reached, _ := events.WatchEvents(ctx, cursor, func(event teamup.Event) {
			if event.EventType == "config.changed" && event.TargetServiceID == own {
				_ = manager.applyConfig(ctx)
			}
		}, func(position int64) {
			attempt = 0
			manager.watch.update(func() { manager.watch.cursor = position })
		})
		cursor = max(cursor, reached)
		if ctx.Err() != nil {
			break
		}
		attempt++
		select {
		case <-ctx.Done():
		case <-time.After(backoff(attempt)):
		}
		if ctx.Err() == nil {
			_ = manager.applyConfig(ctx)
		}
	}
	return ctx.Err()
}

// awaitConfig is the gate a Create passes before it selects a template. The
// room's configuration must be applied, and the watcher must have handled every
// event up to the command's own sequence, so a change committed before the
// command is in force when it runs. Without a watcher there is nothing to wait
// for. It fails rather than guess.
func (manager *NativeManager) awaitConfig(ctx context.Context, sequence int64) error {
	wait := manager.configWait
	if wait <= 0 {
		wait = defaultConfigWait
	}
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	for {
		manager.watch.mu.Lock()
		watching, cursor, notApplied, changed := manager.watch.watching, manager.watch.cursor, manager.watch.notApplied, manager.watch.changed
		if changed == nil && watching {
			manager.watch.changed = make(chan struct{})
			changed = manager.watch.changed
		}
		manager.watch.mu.Unlock()
		switch {
		case !watching:
			return nil
		case notApplied != nil:
			return fmt.Errorf("the room's configuration could not be applied: %w", notApplied)
		case cursor >= sequence:
			return nil
		}
		select {
		case <-changed:
		case <-timeout.C:
			return fmt.Errorf("the room's configuration is not confirmed up to this command (stream at %d, command at %d)", cursor, sequence)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

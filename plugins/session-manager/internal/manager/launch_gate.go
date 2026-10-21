package manager

import (
	"context"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

// launchClock is the gate's clock: monotonic now, and a timer that can be stopped. Tests inject their own.
type launchClock interface {
	Now() time.Time
	Timer(delay time.Duration) (<-chan time.Time, func())
}

type realLaunchClock struct{}

func (realLaunchClock) Now() time.Time { return time.Now() }
func (realLaunchClock) Timer(delay time.Duration) (<-chan time.Time, func()) {
	timer := time.NewTimer(delay)
	return timer.C, func() { timer.Stop() }
}

// launchGate spaces Claude launches: the first goes at once and each launch that starts, failed ones included, moves the
// next allowed start on by gap. Waiters go in the order they arrived, wait outside every manager lock, and leave without
// using a slot when their context ends. A gap of zero makes the gate do nothing at all.
type launchGate struct {
	gap   time.Duration
	clock launchClock

	mu     sync.Mutex
	next   time.Time
	queue  []*launchWaiter
	holder *launchWaiter
}

type launchWaiter struct{ ready chan struct{} }

// launchSlot is a waiter's place at the head of the gate. It is held until the launch starts or is abandoned.
type launchSlot struct {
	gate *launchGate
	w    *launchWaiter
	once sync.Once
}

func newLaunchGate(gap time.Duration, clock launchClock) *launchGate {
	if clock == nil {
		clock = realLaunchClock{}
	}
	return &launchGate{gap: gap, clock: clock}
}

// acquire waits for this caller's turn and for the gap since the previous launch to pass. The caller must then call
// started just before it launches, or release if it does not launch.
func (gate *launchGate) acquire(ctx context.Context) (*launchSlot, error) {
	if gate == nil || gate.gap <= 0 {
		return &launchSlot{}, nil
	}
	waiter := &launchWaiter{ready: make(chan struct{})}
	gate.mu.Lock()
	gate.queue = append(gate.queue, waiter)
	gate.promoteLocked()
	gate.mu.Unlock()
	slot := &launchSlot{gate: gate, w: waiter}
	select {
	case <-waiter.ready:
	case <-ctx.Done():
		gate.leave(waiter)
		return nil, ctx.Err()
	}
	// At the head: wait out what is left of the gap.
	gate.mu.Lock()
	delay := gate.next.Sub(gate.clock.Now())
	gate.mu.Unlock()
	if delay > 0 {
		fire, stop := gate.clock.Timer(delay)
		select {
		case <-fire:
		case <-ctx.Done():
			stop()
			gate.leave(waiter)
			return nil, ctx.Err()
		}
		stop()
	}
	return slot, nil
}

func (gate *launchGate) promoteLocked() {
	if gate.holder == nil && len(gate.queue) > 0 {
		gate.holder = gate.queue[0]
		gate.queue = gate.queue[1:]
		close(gate.holder.ready)
	}
}

// leave removes a waiter that is not launching, whether it is still queued or already at the head.
func (gate *launchGate) leave(waiter *launchWaiter) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.holder == waiter {
		gate.holder = nil
	} else {
		for i, queued := range gate.queue {
			if queued == waiter {
				gate.queue = append(gate.queue[:i], gate.queue[i+1:]...)
				break
			}
		}
	}
	gate.promoteLocked()
}

// started records that the launch is starting now: the next one may start one gap later. It frees the head for the next
// waiter, which then waits out that gap.
func (slot *launchSlot) started() {
	if slot == nil || slot.gate == nil {
		return
	}
	slot.once.Do(func() {
		gate := slot.gate
		gate.mu.Lock()
		defer gate.mu.Unlock()
		gate.next = gate.clock.Now().Add(gate.gap)
		gate.holder = nil
		gate.promoteLocked()
	})
}

// release gives the place up without a launch. It uses no slot, and does nothing after started.
func (slot *launchSlot) release() {
	if slot == nil || slot.gate == nil {
		return
	}
	slot.once.Do(func() { slot.gate.leave(slot.w) })
}

// claudeLaunchGate is the manager's one gate for Claude launches, built from the configured gap on first use.
func (manager *NativeManager) claudeLaunchGate() *launchGate {
	manager.launchGateOnce.Do(func() {
		if manager.launchGate != nil {
			return
		}
		gap, err := manager.config.ClaudeLaunchGap()
		if err != nil {
			gap = config.DefaultClaudeLaunchGap
		}
		manager.launchGate = newLaunchGate(gap, nil)
	})
	return manager.launchGate
}

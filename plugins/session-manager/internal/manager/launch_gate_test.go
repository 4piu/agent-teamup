package manager

import (
	"context"
	"sync"
	"testing"
	"time"
)

// fakeLaunchClock is a manual monotonic clock whose timers fire when it is advanced.
type fakeLaunchClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeLaunchTimer
	made   int
}

type fakeLaunchTimer struct {
	due     time.Time
	fire    chan time.Time
	stopped bool
}

func newFakeLaunchClock() *fakeLaunchClock {
	return &fakeLaunchClock{now: time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeLaunchClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeLaunchClock) Timer(delay time.Duration) (<-chan time.Time, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &fakeLaunchTimer{due: c.now.Add(delay), fire: make(chan time.Time, 1)}
	c.timers = append(c.timers, timer)
	c.made++
	return timer.fire, func() { c.mu.Lock(); timer.stopped = true; c.mu.Unlock() }
}

func (c *fakeLaunchClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var due []*fakeLaunchTimer
	for _, timer := range c.timers {
		if !timer.stopped && !timer.due.After(now) {
			timer.stopped = true
			due = append(due, timer)
		}
	}
	c.mu.Unlock()
	for _, timer := range due {
		timer.fire <- now
	}
}

func (c *fakeLaunchClock) timersMade() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.made
}

// waiting reports how many callers are at or behind the head of the gate.
func (g *launchGate) waiting() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := len(g.queue)
	if g.holder != nil {
		n++
	}
	return n
}

// launcher takes its turn at the gate and, like a real launch, calls started and records when.
func launcher(t *testing.T, gate *launchGate, clock *fakeLaunchClock, ctx context.Context, starts chan<- time.Time, errs chan<- error) {
	t.Helper()
	go func() {
		slot, err := gate.acquire(ctx)
		if err != nil {
			errs <- err
			return
		}
		starts <- clock.Now()
		slot.started()
	}()
}

func queued(t *testing.T, gate *launchGate, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for gate.waiting() != n {
		if time.Now().After(deadline) {
			t.Fatalf("waiting = %d, want %d", gate.waiting(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// launched waits until a launch has started through the gate.
func launched(t *testing.T, gate *launchGate) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		gate.mu.Lock()
		done := !gate.next.IsZero()
		gate.mu.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the first launch did not start")
		}
		time.Sleep(time.Millisecond)
	}
}

func next(t *testing.T, starts <-chan time.Time) time.Time {
	t.Helper()
	select {
	case at := <-starts:
		return at
	case <-time.After(2 * time.Second):
		t.Fatal("no launch started")
		return time.Time{}
	}
}

func none(t *testing.T, starts <-chan time.Time) {
	t.Helper()
	select {
	case at := <-starts:
		t.Fatalf("a launch started early at %v", at)
	case <-time.After(30 * time.Millisecond):
	}
}

// C-3: four launches asked for together start one gap apart, in the order they came, the first at once.
func TestLaunchGateSpacesLaunchesInArrivalOrder(t *testing.T) {
	clock := newFakeLaunchClock()
	gate := newLaunchGate(3*time.Second, clock)
	start := clock.Now()
	starts, errs := make(chan time.Time, 4), make(chan error, 4)
	order := make(chan int, 4)
	for i := 0; i < 4; i++ {
		i := i
		go func() {
			slot, err := gate.acquire(context.Background())
			if err != nil {
				errs <- err
				return
			}
			order <- i
			starts <- clock.Now()
			slot.started()
		}()
		if i == 0 {
			launched(t, gate) // the first goes at once and is not queued
		} else {
			queued(t, gate, i) // each is queued before the next is asked
		}
	}
	for k := 0; k < 4; k++ {
		if k > 0 {
			none(t, starts)
			clock.Advance(3 * time.Second)
		}
		if at := next(t, starts); at.Sub(start) != time.Duration(k)*3*time.Second {
			t.Fatalf("launch %d started at +%v", k, at.Sub(start))
		}
		if got := <-order; got != k {
			t.Fatalf("launch %d went in position %d", got, k)
		}
	}
	select {
	case err := <-errs:
		t.Fatal(err)
	default:
	}
}

// With a gap of zero nothing waits, nothing is serialised and no timer is made.
func TestLaunchGateWithNoGapNeverBlocks(t *testing.T) {
	clock := newFakeLaunchClock()
	gate := newLaunchGate(0, clock)
	var slots []*launchSlot
	// If a gap of zero ever queued, the third caller would wait for ever on the fake clock; the deadline turns that into a
	// quick failure with a clear message.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	for i := 0; i < 3; i++ {
		slot, err := gate.acquire(ctx)
		if err != nil {
			t.Fatalf("caller %d was held at a gate with no gap: %v", i+1, err)
		}
		slots = append(slots, slot) // none started yet: still no one blocks
	}
	if clock.timersMade() != 0 || gate.waiting() != 0 {
		t.Fatalf("timers=%d waiting=%d", clock.timersMade(), gate.waiting())
	}
	for _, slot := range slots {
		slot.started()
		slot.release()
	}
	var nilGate *launchGate
	if slot, err := nilGate.acquire(context.Background()); err != nil || slot == nil {
		t.Fatalf("a missing gate must not block: %v", err)
	}
}

// A place given up without a launch uses no slot: the next caller goes at once, even after a launch moved the clock.
func TestLaunchGateReleaseWithoutLaunchUsesNoSlot(t *testing.T) {
	clock := newFakeLaunchClock()
	gate := newLaunchGate(3*time.Second, clock)
	first, err := gate.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first.release()
	first.started() // after release it does nothing
	// The fake clock never moves by itself, so a wait would run into this deadline instead of hanging the test.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	second, err := gate.acquire(ctx)
	if err != nil || clock.timersMade() != 0 {
		t.Fatalf("second waited: err=%v timers=%d", err, clock.timersMade())
	}
	second.started()
}

// C-4: a waiter whose context ends leaves without using a slot or blocking the ones behind it, whether it was at the
// head or still queued.
func TestLaunchGateCancelledWaitersUseNoSlotAndBlockNoOne(t *testing.T) {
	clock := newFakeLaunchClock()
	gate := newLaunchGate(3*time.Second, clock)
	start := clock.Now()
	starts, errs := make(chan time.Time, 4), make(chan error, 4)
	launcher(t, gate, clock, context.Background(), starts, errs) // goes at once
	if at := next(t, starts); at != start {
		t.Fatalf("first launch at %v", at)
	}
	headCtx, cancelHead := context.WithCancel(context.Background())
	launcher(t, gate, clock, headCtx, starts, errs) // the head, waiting out the gap
	queued(t, gate, 1)
	queuedCtx, cancelQueued := context.WithCancel(context.Background())
	launcher(t, gate, clock, queuedCtx, starts, errs) // queued behind it
	queued(t, gate, 2)
	launcher(t, gate, clock, context.Background(), starts, errs) // the one that should launch next
	queued(t, gate, 3)
	cancelQueued()
	if err := <-errs; err == nil {
		t.Fatal("the queued waiter did not fail")
	}
	cancelHead()
	if err := <-errs; err == nil {
		t.Fatal("the head waiter did not fail")
	}
	queued(t, gate, 1)
	none(t, starts)
	clock.Advance(3 * time.Second)
	if at := next(t, starts); at.Sub(start) != 3*time.Second {
		t.Fatalf("the survivor launched at +%v, want +3s: a cancelled waiter used a slot", at.Sub(start))
	}
}

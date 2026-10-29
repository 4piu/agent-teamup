package activity

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newGate(t *testing.T) (*Gate, *clock) {
	t.Helper()
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	gate := New(Config{IdleTimeout: 10 * time.Minute, Recheck: 15 * time.Second, Now: c.Now})
	gate.SetReady()
	return gate, c
}

func use(t *testing.T, gate *Gate) {
	t.Helper()
	settle, err := gate.AdmitUse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	settle.Done()
}

func TestActivityRefreshesTheSingleIdleTimeout(t *testing.T) {
	gate, c := newGate(t)
	c.advance(29 * time.Second)
	if _, ok := gate.TryClose(); ok {
		t.Fatal("closed before idle timeout")
	}
	use(t, gate)
	if gate.Snapshot().Phase != PhaseActive {
		t.Fatal("activity phase is not active")
	}
	c.advance(5 * time.Minute)
	if _, ok := gate.TryClose(); ok {
		t.Fatal("closed before idle timeout after use")
	}
	c.advance(5 * time.Minute)
	closing, ok := gate.TryClose()
	if !ok {
		t.Fatal("did not close after the idle timeout")
	}
	if !closing.Decide(HoldCounts{}, nil) || !gate.Draining() {
		t.Fatal("an empty read did not drain")
	}
}

func TestUnusedServerStopsAfterIdleTimeout(t *testing.T) {
	gate, c := newGate(t)
	c.advance(10 * time.Minute)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(HoldCounts{}, nil) {
		t.Fatal("an unused server did not drain after idle timeout")
	}
	if gate.Snapshot().Phase != PhaseActive {
		t.Fatal("phase changed without a use")
	}
}

func TestNotReadyNeverCloses(t *testing.T) {
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	gate := New(Config{IdleTimeout: time.Second, Now: c.Now})
	c.advance(time.Hour)
	if _, ok := gate.TryClose(); ok {
		t.Fatal("closed before ready")
	}
}

func TestInflightUseAndReservationBlockClose(t *testing.T) {
	gate, c := newGate(t)
	settle, err := gate.AdmitUse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Hour)
	if _, ok := gate.TryClose(); ok {
		t.Fatal("closed with an unsettled use")
	}
	settle.Done()
	settle.Done() // once only
	c.advance(10 * time.Minute)
	reservation, err := gate.Reserve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := gate.TryClose(); ok {
		t.Fatal("closed with an open reservation")
	}
	reservation.Done()
	reservation.Done()
	if _, ok := gate.TryClose(); !ok {
		t.Fatal("a double Done left a count behind")
	}
}

func TestSettleRefreshesLastUse(t *testing.T) {
	gate, c := newGate(t)
	settle, _ := gate.AdmitUse(context.Background())
	c.advance(20 * time.Minute) // a long finite request
	settle.Done()
	c.advance(9 * time.Minute)
	if _, ok := gate.TryClose(); ok {
		t.Fatal("idle timeout ran from admission instead of settlement")
	}
}

func TestHoldFoundReopensAndRechecksLater(t *testing.T) {
	gate, c := newGate(t)
	c.advance(10 * time.Minute)
	closing, _ := gate.TryClose()
	if closing.Decide(HoldCounts{Fixture: 1}, nil) {
		t.Fatal("drained with a hold")
	}
	use(t, gate) // admission is open again
	c.advance(10 * time.Minute)
	if _, ok := gate.TryClose(); !ok {
		t.Fatal("did not close again")
	}
	if obs := gate.Snapshot().Observation; obs == nil || obs.Counts.Fixture != 1 {
		t.Fatalf("observation = %+v", obs)
	}
}

func TestRecheckDelayAfterHold(t *testing.T) {
	gate, c := newGate(t)
	c.advance(10 * time.Minute)
	closing, _ := gate.TryClose()
	closing.Decide(HoldCounts{Fixture: 1}, nil)
	if _, ok := gate.TryClose(); ok {
		t.Fatal("rechecked immediately")
	}
	c.advance(15 * time.Second)
	if _, ok := gate.TryClose(); !ok {
		t.Fatal("did not recheck after the delay")
	}
}

func TestReadFailureNeverDrains(t *testing.T) {
	gate, c := newGate(t)
	c.advance(10 * time.Minute)
	closing, _ := gate.TryClose()
	if closing.Decide(HoldCounts{}, errors.New("read timeout")) {
		t.Fatal("a failed read drained")
	}
	if gate.Draining() {
		t.Fatal("draining after a failed read")
	}
	if gate.Snapshot().Observation != nil {
		t.Fatal("a failed read was recorded as an observation")
	}
	use(t, gate)
}

func TestClosingWaitersAndDecision(t *testing.T) {
	for _, drain := range []bool{false, true} {
		gate, c := newGate(t)
		c.advance(10 * time.Minute)
		closing, _ := gate.TryClose()
		result := make(chan error, 2)
		go func() {
			settle, err := gate.AdmitUse(context.Background())
			settle.Done()
			result <- err
		}()
		go func() {
			reservation, err := gate.Reserve(context.Background())
			reservation.Done()
			result <- err
		}()
		time.Sleep(20 * time.Millisecond)
		select {
		case err := <-result:
			t.Fatalf("admitted while closing: %v", err)
		default:
		}
		counts := HoldCounts{}
		if !drain {
			counts.Fixture = 1
		}
		closing.Decide(counts, nil)
		for i := 0; i < 2; i++ {
			err := <-result
			if drain && !errors.Is(err, ErrDraining) {
				t.Fatalf("drain=%v: err=%v", drain, err)
			}
			if !drain && err != nil {
				t.Fatalf("drain=%v: err=%v", drain, err)
			}
		}
	}
}

func TestCancelledWaiterChangesNothing(t *testing.T) {
	gate, c := newGate(t)
	c.advance(10 * time.Minute)
	closing, _ := gate.TryClose()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := gate.AdmitUse(ctx)
		done <- err
	}()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if !closing.Decide(HoldCounts{}, nil) {
		t.Fatal("a cancelled waiter left a use counted")
	}
}

func TestUpDuringCloseWins(t *testing.T) {
	gate, c := newGate(t)
	c.advance(10 * time.Minute)
	closing, _ := gate.TryClose()
	waiter := make(chan error, 1)
	go func() {
		settle, err := gate.AdmitUse(context.Background())
		settle.Done()
		waiter <- err
	}()
	time.Sleep(10 * time.Millisecond)
	gate.SetManual(true)
	if err := <-waiter; err != nil {
		t.Fatalf("up did not wake the waiter: %v", err)
	}
	if closing.Decide(HoldCounts{}, nil) || gate.Draining() {
		t.Fatal("a stale close drained after up")
	}
	c.advance(time.Hour)
	if _, ok := gate.TryClose(); ok {
		t.Fatal("closed under a manual hold")
	}
}

func TestDownDuringCloseWins(t *testing.T) {
	gate, c := newGate(t)
	c.advance(10 * time.Minute)
	closing, _ := gate.TryClose()
	gate.BeginDrain()
	if closing.Decide(HoldCounts{Fixture: 3}, nil) {
		t.Fatal("stale decision reported drain")
	}
	if !gate.Draining() {
		t.Fatal("a stale hold-found decision reopened an explicit drain")
	}
	if _, err := gate.AdmitUse(context.Background()); !errors.Is(err, ErrDraining) {
		t.Fatalf("err = %v", err)
	}
}

func TestManualHoldIgnoredByBeginDrain(t *testing.T) {
	gate, _ := newGate(t)
	gate.SetManual(true)
	gate.BeginDrain()
	if !gate.Draining() {
		t.Fatal("manual hold blocked an explicit drain")
	}
}

func TestOldReadAfterNewCloseIsNoOp(t *testing.T) {
	gate, c := newGate(t)
	c.advance(10 * time.Minute)
	first, _ := gate.TryClose()
	gate.SetManual(true) // invalidates the first close
	gate.SetManual(false)
	second, ok := gate.TryClose()
	if !ok {
		t.Fatal("second close refused")
	}
	if first.Decide(HoldCounts{Fixture: 1}, nil) {
		t.Fatal("old read drained")
	}
	// The old decision must not have reopened the newer closing window.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := gate.Reserve(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("old decision reopened the newer close: err=%v", err)
	}
	if !second.Decide(HoldCounts{}, nil) {
		t.Fatal("the current close could not decide")
	}
}

func TestPanicPathFinalizes(t *testing.T) {
	gate, c := newGate(t)
	func() {
		defer func() { _ = recover() }()
		settle, _ := gate.AdmitUse(context.Background())
		defer settle.Done()
		panic("handler")
	}()
	c.advance(10 * time.Minute)
	if _, ok := gate.TryClose(); !ok {
		t.Fatal("a panicking handler left a use counted")
	}
}

func TestConcurrentAdmissionAndClose(t *testing.T) {
	gate, c := newGate(t)
	c.advance(time.Hour)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				if settle, err := gate.AdmitUse(ctx); err == nil {
					settle.Done()
				}
				if reservation, err := gate.Reserve(ctx); err == nil {
					reservation.Done()
				}
				cancel()
			}
		}()
	}
	for i := 0; i < 200; i++ {
		if closing, ok := gate.TryClose(); ok {
			closing.Decide(HoldCounts{Fixture: 1}, nil)
		}
		c.advance(time.Hour)
	}
	close(stop)
	wg.Wait()
	snapshot := gate.Snapshot()
	if snapshot.Draining {
		t.Fatal("drained with a hold present")
	}
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.inflight != 0 || gate.reserved != 0 || gate.mode != modeOpen {
		t.Fatalf("leaked state: inflight=%d reserved=%d mode=%d", gate.inflight, gate.reserved, gate.mode)
	}
}

func TestCancelledContextIsNeverAdmitted(t *testing.T) {
	gate, c := newGate(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gate.AdmitUse(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled use = %v", err)
	}
	if _, err := gate.Reserve(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled reservation = %v", err)
	}
	snapshot := gate.Snapshot()
	if snapshot.Phase != PhaseActive || !snapshot.LastUse.Equal(time.Unix(1_800_000_000, 0)) {
		t.Fatalf("a cancelled admission changed state: %+v", snapshot)
	}
	// Cancel while closing, then reopen: the woken caller must not be admitted.
	c.advance(10 * time.Minute)
	closing, _ := gate.TryClose()
	waitCtx, waitCancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := gate.Reserve(waitCtx)
		done <- err
	}()
	time.Sleep(10 * time.Millisecond)
	waitCancel()
	closing.Decide(HoldCounts{Fixture: 1}, nil)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel+reopen = %v", err)
	}
	gate.mu.Lock()
	inflight, reserved := gate.inflight, gate.reserved
	gate.mu.Unlock()
	if inflight != 0 || reserved != 0 {
		t.Fatalf("counts after cancellation: inflight=%d reserved=%d", inflight, reserved)
	}
}

func TestReadyStartsTheSingleIdleDeadline(t *testing.T) {
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	gate := New(Config{IdleTimeout: 4 * time.Second, Now: c.Now})
	c.advance(10 * time.Minute)
	gate.SetReady()
	ready := c.Now()
	if snap := gate.Snapshot(); snap.Phase != PhaseActive || !snap.LastUse.Equal(ready) {
		t.Fatalf("ready activity = %+v", snap)
	}
	c.advance(3 * time.Second)
	if _, ok := gate.TryClose(); ok {
		t.Fatal("closed before idle timeout from ready")
	}
	gate.SetReady() // repeated readiness cannot reset activity.
	c.advance(time.Second)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(HoldCounts{}, nil) {
		t.Fatal("did not drain at idle timeout from ready")
	}
}

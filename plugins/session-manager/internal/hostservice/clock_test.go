package hostservice

import (
	"sync"
	"testing"
	"time"
)

// fastClock replaces the refresh clock for one test: every reading moves it on
// by step, so a retry that waits a refresh interval comes due after a few
// heartbeats instead of minutes. It must be installed before the service starts.
func fastClock(t *testing.T, step time.Duration) {
	t.Helper()
	var mu sync.Mutex
	now := time.Now()
	clock = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(step)
		return now
	}
	t.Cleanup(func() { clock = time.Now })
}

// frozenClock stops the refresh clock; advance moves it on by hand.
func frozenClock(t *testing.T) (advance func(time.Duration)) {
	t.Helper()
	var mu sync.Mutex
	now := time.Now()
	clock = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	t.Cleanup(func() { clock = time.Now })
	return func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
}

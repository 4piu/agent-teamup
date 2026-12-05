package hostservice

// R-2: a capability build and a requested conversation read never read the same app at the same time, in either order.

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"sync/atomic"
	"testing"
	"time"
)

type overlapApp struct {
	serviceApp
	caps    atomic.Int32
	entered chan string
	release chan struct{}
}

func (a *overlapApp) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	if a.caps.Add(1) > 1 {
		a.entered <- "capability"
		select {
		case <-a.release:
		case <-ctx.Done():
			return adapter.Capabilities{}, ctx.Err()
		}
	}
	return a.serviceApp.Capabilities(ctx)
}
func (a *overlapApp) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	a.entered <- "candidates"
	select {
	case <-a.release:
		return []adapter.Candidate{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func TestCapabilityAndCandidateReadsOfAnAppAreSerialized(t *testing.T) {
	for _, first := range []string{"capability", "candidates"} {
		t.Run(first, func(t *testing.T) {
			frozenClock(t)
			b, room, _ := serviceFixture(t)
			app := &overlapApp{entered: make(chan string, 8), release: make(chan struct{})}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
			defer func() {
				cancel()
				close(app.release)
				if err := receive(t, done); err != nil {
					t.Error(err)
				}
			}()
			watch := receive(t, room.watch)
			event := func(kind string, seq int64) {
				if kind == "capability" {
					room.setCandidateRefresh("60000")
					watch(teamup.Event{EventType: "config.changed", Sequence: seq})
				} else {
					watch(teamup.Event{EventType: "host.candidates_requested", Sequence: seq})
				}
			}
			event(first, 1)
			if got := receive(t, app.entered); got != first {
				t.Fatal(got)
			}
			second := "capability"
			if first == second {
				second = "candidates"
			}
			event(second, 2)
			select {
			case got := <-app.entered:
				t.Fatalf("%s read started while %s was still blocked", got, first)
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
}

// slowUnavailable fails every capability read; the second one stays open until released.
type slowUnavailable struct {
	serviceApp
	reads   atomic.Int32
	entered chan int32
	release chan struct{}
}

func (a *slowUnavailable) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	n := a.reads.Add(1)
	a.entered <- n
	if n == 2 {
		select {
		case <-a.release:
		case <-ctx.Done():
			return adapter.Capabilities{}, ctx.Err()
		}
	}
	return adapter.Capabilities{}, errors.New("unavailable")
}

// R-11: a retry of an unavailable app that spans several heartbeats is not followed at once by another retry the running one covered.
func TestSlowUnavailableRetryIsNotRepeatedBeforeTheInterval(t *testing.T) {
	advance := frozenClock(t)
	b, room, _ := serviceFixture(t)
	app := &slowUnavailable{entered: make(chan int32, 16), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	defer func() {
		cancel()
		if err := receive(t, done); err != nil {
			t.Error(err)
		}
	}()
	_ = receive(t, room.watch)
	if n := receive(t, app.entered); n != 1 {
		t.Fatal(n)
	}
	advance(11 * time.Minute)
	if n := receive(t, app.entered); n != 2 {
		t.Fatal(n)
	}
	time.Sleep(350 * time.Millisecond)
	close(app.release)
	select {
	case n := <-app.entered:
		t.Fatalf("capability read %d began right after the failed read 2, before another refresh interval", n)
	case <-time.After(350 * time.Millisecond):
	}
}

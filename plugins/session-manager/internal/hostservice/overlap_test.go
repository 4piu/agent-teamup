package hostservice

// R-2: a capability build and a requested conversation read never read the same app at the same time, in either order.

import (
	"context"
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

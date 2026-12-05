package hostservice

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type slowCapabilityApp struct {
	*serviceApp
	initialFailure bool
	calls          atomic.Int32
	started        chan struct{}
	release        chan struct{}
}

func (a *slowCapabilityApp) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	if a.calls.Add(1) == 1 {
		if a.initialFailure {
			return adapter.Capabilities{}, context.DeadlineExceeded
		}
		return a.serviceApp.Capabilities(ctx)
	}
	select {
	case a.started <- struct{}{}:
	default:
	}
	select {
	case <-a.release:
		return adapter.Capabilities{Models: []adapter.ModelChoice{{Model: "recovered"}}}, nil
	case <-ctx.Done():
		return adapter.Capabilities{}, ctx.Err()
	}
}

type heartbeatRoom struct {
	*refreshRoom
	beats chan time.Time
}

func (r *heartbeatRoom) Publish(context.Context, bool, []teamup.PublishedOperation) error {
	r.beats <- time.Now()
	return nil
}

func TestSlowCapabilityReadKeepsHeartbeatSchedule(t *testing.T) {
	for _, trigger := range []string{"pending retry", "configuration change"} {
		t.Run(trigger, func(t *testing.T) {
			if trigger == "pending retry" {
				fastClock(t, time.Minute)
			}
			b, base, app := serviceFixture(t)
			r := &heartbeatRoom{refreshRoom: &refreshRoom{serviceRoom: base, caps: make(chan teamup.HostCapabilityReport, 32)}, beats: make(chan time.Time, 32)}
			p := &slowCapabilityApp{serviceApp: app, initialFailure: trigger == "pending retry", started: make(chan struct{}, 1), release: make(chan struct{})}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- run(ctx, b, r, func() adapter.Adapter { return p }) }()
			t.Cleanup(func() {
				cancel()
				if err := receive(t, done); err != nil {
					t.Error(err)
				}
			})
			_ = receive(t, r.caps)
			watch := receive(t, r.watch)
			last := receive(t, r.beats)
			if trigger == "configuration change" {
				base.setCandidateRefresh("60000")
				watch(teamup.Event{EventType: "config.changed", Sequence: 1})
			}
			_ = receive(t, p.started)
			// Hold the native read across several intervals. Heartbeats must
			// continue before the read returns, with scheduling tolerance.
			for i := 0; i < 3; i++ {
				select {
				case at := <-r.beats:
					if gap := at.Sub(last); gap > 250*time.Millisecond {
						t.Fatalf("native capability read delayed heartbeat: gap %s", gap)
					}
					last = at
				case <-time.After(250 * time.Millisecond):
					t.Fatal("heartbeat stalled while native capability read was pending")
				}
			}
			close(p.release)
			c := receive(t, r.caps)
			if len(c.Adapters) != 1 || !c.Adapters[0].Available || len(c.Adapters[0].Models) != 1 || c.Adapters[0].Models[0].Model != "recovered" {
				t.Fatal("completed capability read was not published", c)
			}
		})
	}
}

package hostservice

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type recoveringRefreshApp struct {
	serviceApp
	recoverOn int32
	reads     atomic.Int32
	entered   chan string
	resume    chan struct{}
}

func (a *recoveringRefreshApp) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	read := a.reads.Add(1)
	if read > 1 {
		if err := a.waitRead(ctx, "capabilities"); err != nil {
			return adapter.Capabilities{}, err
		}
	}
	if read < a.recoverOn {
		return adapter.Capabilities{}, errors.New("native failure")
	}
	return a.serviceApp.Capabilities(ctx)
}

func (a *recoveringRefreshApp) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	if err := a.waitRead(ctx, "candidates"); err != nil {
		return nil, err
	}
	return []adapter.Candidate{{Conversation: "recovered", Folder: "/project"}}, nil
}

func (a *recoveringRefreshApp) waitRead(ctx context.Context, kind string) error {
	a.entered <- kind
	select {
	case <-a.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type unavailableRefreshRoom struct {
	*serviceRoom
	caps          chan teamup.HostCapabilityReport
	pulses        chan struct{}
	releaseReport <-chan struct{}
}

func (r *unavailableRefreshRoom) PutHostReport(ctx context.Context, report teamup.HostCapabilityReport) error {
	r.caps <- report
	if r.releaseReport != nil && report.Adapters[0].Available {
		select {
		case <-r.releaseReport:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (r *unavailableRefreshRoom) Publish(context.Context, bool, []teamup.PublishedOperation) error {
	select {
	case r.pulses <- struct{}{}:
	default:
	}
	return nil
}

func TestRequestedCandidateRefreshRetriesUnavailableApps(t *testing.T) {
	for _, tc := range []struct {
		name      string
		recoverOn int32
	}{
		{"recovery before list", 2},
		{"coalesced requests during retry", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frozenClock(t)
			b, base, _ := serviceFixture(t)
			app := &recoveringRefreshApp{recoverOn: tc.recoverOn, entered: make(chan string, 8), resume: make(chan struct{}, 8)}
			room := &unavailableRefreshRoom{serviceRoom: base, caps: make(chan teamup.HostCapabilityReport, 8), pulses: make(chan struct{}, 16)}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
			t.Cleanup(func() {
				cancel()
				if err := receive(t, done); err != nil {
					t.Error(err)
				}
			})
			watch := receive(t, room.watch)
			if report := receive(t, room.caps); len(report.Adapters) != 1 || report.Adapters[0].Available {
				t.Fatalf("unexpected initial report: %+v", report)
			}
			request := func(sequence int64) {
				watch(teamup.Event{EventType: "host.candidates_requested", Sequence: sequence})
			}
			expectRead := func(want string) {
				t.Helper()
				if got := receive(t, app.entered); got != want {
					t.Fatalf("read %q, want %q", got, want)
				}
			}

			request(1)
			expectRead("capabilities")
			if tc.recoverOn == 3 {
				request(2)
				request(3)
				// Let the event loop handle both requests while the current retry is blocked.
				for range 3 {
					receive(t, room.pulses)
				}
				select {
				case got := <-app.entered:
					t.Fatalf("overlapping read: %s", got)
				default:
				}
				app.resume <- struct{}{}
				expectRead("capabilities")
			}
			app.resume <- struct{}{}
			expectRead("candidates")
			select {
			case report := <-room.caps:
				t.Fatalf("report sent before candidate round completed: %+v", report)
			default:
			}
			app.resume <- struct{}{}
			report := receive(t, room.caps)
			item := report.Adapters[0]
			if !item.Available || item.UnavailableReason != "" || len(item.Candidates) != 1 || item.Candidates[0].Conversation != "recovered" {
				t.Fatalf("unexpected recovered adapter: %+v", item)
			}
			select {
			case got := <-app.entered:
				t.Fatalf("redundant read: %s", got)
			case extra := <-room.caps:
				t.Fatalf("redundant report: %+v", extra)
			case <-time.After(150 * time.Millisecond):
			}
		})
	}
}

func TestRefreshWakeQueuedAtReadCompletionJoinsPendingRound(t *testing.T) {
	frozenClock(t)
	b, base, _ := serviceFixture(t)
	app := &recoveringRefreshApp{recoverOn: 2, entered: make(chan string, 8), resume: make(chan struct{}, 8)}
	releaseReport := make(chan struct{})
	room := &unavailableRefreshRoom{
		serviceRoom: base, caps: make(chan teamup.HostCapabilityReport, 8),
		pulses: make(chan struct{}, 8), releaseReport: releaseReport,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	t.Cleanup(func() {
		cancel()
		if err := receive(t, done); err != nil {
			t.Error(err)
		}
	})
	watch := receive(t, room.watch)
	_ = receive(t, room.caps)
	request := func(sequence int64) {
		watch(teamup.Event{EventType: "host.candidates_requested", Sequence: sequence})
	}
	expectRead := func(want string) {
		t.Helper()
		if got := receive(t, app.entered); got != want {
			t.Fatalf("read %q, want %q", got, want)
		}
	}

	request(1)
	expectRead("capabilities")
	app.resume <- struct{}{}
	expectRead("candidates")
	request(2)
	// Let the service loop record the request while the first read is blocked.
	for range 3 {
		receive(t, room.pulses)
	}
	app.resume <- struct{}{}
	if report := receive(t, room.caps); !report.Adapters[0].Available {
		t.Fatalf("expected the completed read's recovered app: %+v", report)
	}

	// The completion handler is still sending the first report. This wake joins
	// the already pending request before the handler starts the follow-up read.
	request(3)
	close(releaseReport)
	expectRead("candidates")
	for range 2 {
		receive(t, room.pulses)
	}
	app.resume <- struct{}{}
	select {
	case got := <-app.entered:
		t.Fatalf("third refresh started an unexpected %s read", got)
	case <-time.After(150 * time.Millisecond):
	}
}

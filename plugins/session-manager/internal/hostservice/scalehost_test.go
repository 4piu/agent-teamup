package hostservice

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// countingApp counts conversation-list reads; each returns at once.
type countingApp struct {
	*serviceApp
	reads atomic.Int32
}

func (a *countingApp) Candidates(context.Context) ([]adapter.Candidate, error) {
	a.reads.Add(1)
	return []adapter.Candidate{{Conversation: "c1", Title: "t", Folder: "/p"}}, nil
}

func startCounting(t *testing.T) (*countingApp, *serviceRoom) {
	t.Helper()
	b, room, base := serviceFixture(t)
	app := &countingApp{serviceApp: base}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	t.Cleanup(func() {
		cancel()
		if err := receive(t, done); err != nil {
			t.Error(err)
		}
	})
	return app, room
}

// SCALEHOST R-1: heartbeats never read a list; a request or an elapsed refresh interval does.
func TestHeartbeatsNeverReadConversationLists(t *testing.T) {
	advance := frozenClock(t)
	app, room := startCounting(t)
	watch := receive(t, room.watch)
	time.Sleep(600 * time.Millisecond) // six heartbeats
	if got := app.reads.Load(); got != 0 {
		t.Fatalf("heartbeats read the list %d times", got)
	}
	watch(teamup.Event{EventType: "host.candidates_requested", Sequence: 1})
	waitReads(t, app, 1)
	advance(11 * time.Minute)
	waitReads(t, app, 2)
	time.Sleep(500 * time.Millisecond)
	if got := app.reads.Load(); got != 2 {
		t.Fatalf("expected two reads, saw %d", got)
	}
}

func waitReads(t *testing.T, app *countingApp, want int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for app.reads.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("reads=%d, want %d", app.reads.Load(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// SCALEHOST R-2: requests during a read cause exactly one more read.
func TestRequestsDuringAReadCauseOneMoreRead(t *testing.T) {
	frozenClock(t)
	b, base, _ := serviceFixture(t)
	release := make(chan struct{})
	app := &p63RefreshApp{id: config.ClaudeAdapterID, entered: make(chan string, 16), release: release}
	room := &p63RefreshRoom{serviceRoom: base, pulses: make(chan struct{}, 256)}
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
	watch(teamup.Event{EventType: "host.candidates_requested", Sequence: 1})
	receive(t, app.entered)
	for sequence := int64(2); sequence <= 4; sequence++ {
		watch(teamup.Event{EventType: "host.candidates_requested", Sequence: sequence})
	}
	time.Sleep(300 * time.Millisecond)
	if got := app.calls.Load(); got != 1 {
		t.Fatalf("a read started while another ran: %d", got)
	}
	close(release)
	receive(t, app.entered)
	time.Sleep(400 * time.Millisecond)
	if got := app.calls.Load(); got != 2 {
		t.Fatalf("expected exactly one more read, saw %d in all", got)
	}
}

// SCALEHOST R-11: an unavailable app's capability read is retried only after a refresh interval.
func TestUnavailableAppIsReadAgainOnlyAfterTheRefreshInterval(t *testing.T) {
	advance := frozenClock(t)
	r, p, done, _, _ := startRefreshService(t, context.DeadlineExceeded)
	_ = nextCaps(t, r, done)
	_ = receive(t, p.calls) // the start read
	time.Sleep(600 * time.Millisecond)
	select {
	case <-p.calls:
		t.Fatal("an unavailable app was read again before the refresh interval")
	default:
	}
	advance(11 * time.Minute)
	_ = receive(t, p.calls)
}

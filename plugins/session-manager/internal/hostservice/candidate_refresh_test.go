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

type candidateRefreshTestApp struct {
	serviceApp
	id      string
	entered chan string
	release <-chan struct{}
	calls   atomic.Int32
}

func (a *candidateRefreshTestApp) ID() string { return a.id }
func (a *candidateRefreshTestApp) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	a.calls.Add(1)
	a.entered <- a.id
	select {
	case <-a.release:
		return []adapter.Candidate{{Conversation: a.id}}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type candidateRefreshTestRoom struct {
	*serviceRoom
	pulses chan struct{}
}

func (r *candidateRefreshTestRoom) Publish(context.Context, bool, []teamup.PublishedOperation) error {
	r.pulses <- struct{}{}
	return nil
}
func runBlockedRefresh(t *testing.T) (*candidateRefreshTestApp, *candidateRefreshTestRoom, context.CancelFunc, <-chan error) {
	t.Helper()
	b, base, _ := serviceFixture(t)
	release := make(chan struct{})
	app := &candidateRefreshTestApp{id: config.ClaudeAdapterID, entered: make(chan string, 16), release: release}
	room := &candidateRefreshTestRoom{serviceRoom: base, pulses: make(chan struct{}, 32)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	// The initial publish precedes the first heartbeat; a person opening Add
	// existing asks the host for a read.
	receive(t, room.pulses)
	receive(t, room.watch)(teamup.Event{EventType: "host.candidates_requested", Sequence: 1})
	receive(t, app.entered)
	t.Cleanup(func() {
		cancel()
		if err := receive(t, done); err != nil {
			t.Error(err)
		}
	})
	return app, room, cancel, done
}
func TestSlowCandidateReadDoesNotBlockHeartbeats(t *testing.T) {
	_, room, _, _ := runBlockedRefresh(t)
	for i := 0; i < 2; i++ {
		select {
		case <-room.pulses:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("slow candidate read blocked host heartbeat")
		}
	}
}
func TestCandidateRefreshHasOnlyOneInFlightRead(t *testing.T) {
	app, room, _, _ := runBlockedRefresh(t)
	for i := 0; i < 3; i++ {
		select {
		case <-room.pulses:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("host heartbeat stalled while refresh runs")
		}
	}
	if got := app.calls.Load(); got != 1 {
		t.Fatalf("started %d refreshes while first read remains blocked", got)
	}
}
func TestCandidateAdapterReadsOverlap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan string, 3)
	release := make(chan struct{})
	defer close(release)
	fs := map[string]Factory{}
	ids := []string{config.ClaudeAdapterID, config.CodexAdapterID, config.OpenCodeAdapterID}
	for _, id := range ids {
		app := &candidateRefreshTestApp{id: id, entered: entered, release: release}
		fs[id] = func() adapter.Adapter { return app }
	}
	done := make(chan struct{})
	go func() { readAdapterCandidates(ctx, ids, fs); close(done) }()
	for range ids {
		select {
		case <-entered:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("candidate adapter reads did not overlap")
		}
	}
	cancel()
	receive(t, done)
}

func TestCandidateMergeKeepsFailuresAndIgnoresRetiredAdapters(t *testing.T) {
	old := []teamup.WorkerCandidate{{Conversation: "kept", Title: "old", Folder: "/project"}}
	report := teamup.HostCapabilityReport{Adapters: []teamup.AdapterCapabilities{
		{Adapter: "ok", Available: true, Candidates: append([]teamup.WorkerCandidate{}, old...)},
		{Adapter: "failed", Available: true, Candidates: append([]teamup.WorkerCandidate{}, old...)},
		{Adapter: "unavailable", Available: false, Candidates: append([]teamup.WorkerCandidate{}, old...)},
	}}
	got := map[string][]adapter.Candidate{
		"ok":          {{Conversation: "fresh", Title: "new", Folder: "/new"}},
		"unavailable": {{Conversation: "discard"}},
		"removed":     {{Conversation: "discard"}},
	}
	if !applyCandidateRead(&report, got) {
		t.Fatal("successful current read was not merged")
	}
	if len(report.Adapters) != 3 || report.Adapters[0].Candidates[0].Conversation != "fresh" {
		t.Fatal(report)
	}
	for _, i := range []int{1, 2} {
		if report.Adapters[i].Candidates[0].Conversation != "kept" {
			t.Fatal("failed or unavailable adapter lost previous candidates", report)
		}
	}
	if applyCandidateRead(&report, got) {
		t.Fatal("unchanged candidates republished")
	}
}

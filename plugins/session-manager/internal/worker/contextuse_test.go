package worker

import (
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// A-2 uses the existing context input so the fail-before check executes on
// the base without requiring the new adapter vocabulary to compile first.
func TestContextuseReportsCoalesce(t *testing.T) {
	a, _, _, room := actorFixture(t, sampleWorker())
	for used := int64(1); used <= 20; used++ {
		mustEvent(t, a, ActorEvent{Context: &teamup.WorkerContext{UsedTokens: used}})
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.reports) > 1 {
		t.Fatalf("20 context changes in one instant sent %d reports, want at most one", len(room.reports))
	}
}

func TestContextuseExitClearsObservation(t *testing.T) {
	w := sampleWorker()
	w.State, w.RunSwitch = "running", "run"
	idle := "idle"
	w.SubState = &idle
	a, _, _, room := actorFixture(t, w)
	mustEvent(t, a, ActorEvent{Context: &teamup.WorkerContext{UsedTokens: 15704}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.reports) == 0 || room.reports[len(room.reports)-1].Context != nil {
		t.Fatalf("exit retained context: %+v", room.reports)
	}
}

package worker

import (
	"context"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// The test uses the existing context input so the fail-before check executes on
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

func TestContextuseTrailingReportUsesNewestAndLifecycleClears(t *testing.T) {
	w := sampleWorker()
	w.State, w.RunSwitch = "running", "run"
	idle := "idle"
	w.SubState = &idle
	join := time.Second
	a, store, app, room, clock := timerActor(t, w, &join)
	mustEvent(t, a, ActorEvent{Connected: true})
	for used := int64(1); used <= 20; used++ {
		mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Context, Context: &adapter.ContextUsage{UsedTokens: used}}})
	}
	room.mu.Lock()
	n := len(room.reports)
	room.mu.Unlock()
	if n != 1 {
		t.Fatalf("context burst sent %d reports after initial connect; want 1", n)
	}
	clock.advance(time.Second)
	deadline := time.Now().Add(time.Second)
	for {
		room.mu.Lock()
		n = len(room.reports)
		var usage *teamup.WorkerContext
		if n > 0 {
			usage = room.reports[n-1].Context
		}
		room.mu.Unlock()
		if n == 2 && usage != nil && usage.UsedTokens == 20 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no trailing newest-value report: count=%d usage=%+v", n, usage)
		}
		time.Sleep(time.Millisecond)
	}
	// A state observation must not wait behind a pending context timer.
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Context, Context: nil}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	room.mu.Lock()
	last := room.reports[len(room.reports)-1]
	room.mu.Unlock()
	if last.Context != nil || last.SubState == nil || *last.SubState != "busy" {
		t.Fatalf("compaction/state report=%+v", last)
	}
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Context, Context: &adapter.ContextUsage{UsedTokens: 100}}})
	// Opening the same stored worker in another host never restores usage.
	stored, err := store.loadWorker(context.Background(), w.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	restartedRoom := &actorRoom{}
	restarted, err := OpenActor(context.Background(), store, stored, app, restartedRoom, ActorOptions{Now: clock.Now, Timer: clock.Timer, AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	mustEvent(t, restarted, ActorEvent{Connected: true})
	restartedRoom.mu.Lock()
	defer restartedRoom.mu.Unlock()
	if len(restartedRoom.reports) == 0 || restartedRoom.reports[0].Context != nil {
		t.Fatalf("restart retained context: %+v", restartedRoom.reports)
	}
}

func TestContextuseClearReplacesConversationWithUnknownContext(t *testing.T) {
	w := sampleWorker()
	w.State, w.RunSwitch = "running", "run"
	idle := "idle"
	w.SubState = &idle
	a, _, _, room := actorFixture(t, w)
	mustEvent(t, a, ActorEvent{Context: &teamup.WorkerContext{UsedTokens: 19872}})
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("clear-contextuse", "clear"))})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.reports) == 0 || room.reports[len(room.reports)-1].Context != nil {
		t.Fatalf("clear retained context: %+v", room.reports)
	}
}

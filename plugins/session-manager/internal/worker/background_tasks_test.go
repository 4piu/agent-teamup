package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestBackgroundTasksReportsImmediately(t *testing.T) {
	w := sampleWorker()
	w.RunSwitch = "run"
	w.State = "running"
	w.SubState = stringPtr("idle")
	a, _, _, room := actorFixture(t, w)

	check := func(want ...int) {
		t.Helper()
		room.mu.Lock()
		defer room.mu.Unlock()
		var got []int
		for _, body := range room.rawBodies {
			var report struct {
				Count *int `json:"background_tasks"`
			}
			if err := json.Unmarshal([]byte(body), &report); err != nil {
				t.Fatal(err)
			}
			if report.Count == nil {
				t.Fatalf("missing background_tasks in %s", body)
			}
			got = append(got, *report.Count)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("report counts = %v, want %v", got, want)
		}
	}

	app := func(kind adapter.EventKind, count int) {
		t.Helper()
		mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: kind, BackgroundTasks: count}})
	}
	mustEvent(t, a, ActorEvent{Connected: true})
	check(0)
	app(adapter.BackgroundTasks, 1)
	check(0, 1)
	app(adapter.BackgroundTasks, 1)
	check(0, 1)
	app(adapter.BackgroundTasks, 10001)
	check(0, 1, 10000)
	app(adapter.BackgroundTasks, 10002)
	check(0, 1, 10000)
	app(adapter.Busy, 0)
	app(adapter.Idle, 0)
	check(0, 1, 10000, 10000, 10000)
	app(adapter.BackgroundTasks, 0)
	check(0, 1, 10000, 10000, 10000, 0)
	app(adapter.BackgroundTasks, 2)
	app(adapter.Exited, 0)
	check(0, 1, 10000, 10000, 10000, 0, 2, 0)
}

func TestBackgroundTasksReportState(t *testing.T) {
	for _, state := range []string{"starting", "recovering", "limited", "stopped", "needs_you"} {
		a := Actor{worker: WorkerRecord{State: state}, backgroundTasks: 3}
		if got := a.workerReport().BackgroundTasks; got != 0 {
			t.Errorf("%s report count = %d, want 0", state, got)
		}
	}
	for _, id := range []string{"opencode-service", "copilot-acp", "antigravity-acp"} {
		a := Actor{worker: WorkerRecord{Adapter: id, State: "running"}}
		if got := a.workerReport().BackgroundTasks; got != 0 {
			t.Errorf("%s report count = %d, want 0", id, got)
		}
	}
}

func TestBackgroundTasksReportAfterCreateCommitRetry(t *testing.T) {
	a, _, _, room := actorFixture(t, sampleWorker())
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("create", "create"))})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.BackgroundTasks, BackgroundTasks: 1}})
	room.mu.Lock()
	room.reportErr = errors.New("answer lost")
	room.mu.Unlock()
	join := ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}}
	if _, err := a.Handle(context.Background(), join); err == nil {
		t.Fatal("wanted lost answer")
	}
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.BackgroundTasks}})
	room.mu.Lock()
	room.reportErr = nil
	room.mu.Unlock()
	mustEvent(t, a, ActorEvent{Connected: true})

	room.mu.Lock()
	defer room.mu.Unlock()
	var counts []int
	var raw []string
	for i, r := range room.reports {
		if r.State == "running" {
			counts = append(counts, r.BackgroundTasks)
			raw = append(raw, room.rawBodies[i])
		}
	}
	if !slices.Equal(counts, []int{1, 1, 0}) {
		t.Fatalf("running report counts = %v, want first attempt, exact retry, then current count", counts)
	}
	if raw[0] != raw[1] {
		t.Fatal("commit retry changed the journaled report")
	}
}

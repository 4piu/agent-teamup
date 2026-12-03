package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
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

// H-1: the adapter has not sent a task list for the new process when the
// connector joins. Its first running report must have an empty count.
func TestBackgroundTasksResetAfterProcessExit(t *testing.T) {
	w := sampleWorker()
	w.RunSwitch = "run"
	w.State = "running"
	w.SubState = stringPtr("idle")
	w.SubjectNamespace = stringPtr("claude")
	w.SubjectValue = stringPtr("session")
	w.LaunchNonce = stringPtr("old-nonce")
	a, _, _, room := actorFixture(t, w)

	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.BackgroundTasks, BackgroundTasks: 2}})
	room.mu.Lock()
	beforeExit := append([]teamup.WorkerReport(nil), room.reports...)
	room.mu.Unlock()
	if len(beforeExit) != 1 || beforeExit[0].State != "running" || beforeExit[0].BackgroundTasks != 2 {
		t.Fatalf("reports before exit = %+v, want one running report with count 2", beforeExit)
	}

	view := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
	if view.Worker.State != "recovering" {
		t.Fatalf("state after exit = %s, want recovering", view.Worker.State)
	}
	mustEvent(t, a, ActorEvent{RecoveryTick: true})
	view = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	if view.Worker.State != "running" {
		t.Fatalf("state after rejoin = %s, want running", view.Worker.State)
	}

	room.mu.Lock()
	defer room.mu.Unlock()
	for _, report := range room.reports[len(beforeExit):] {
		if report.BackgroundTasks != 0 {
			t.Fatalf("%s report after exit has count %d, want 0", report.State, report.BackgroundTasks)
		}
		if report.State == "running" {
			return
		}
	}
	t.Fatal("no running report after rejoin")
}

func TestBackgroundTasksStopReportsZeroWithPendingTasks(t *testing.T) {
	w := sampleWorker()
	w.RunSwitch = "run"
	w.State = "running"
	w.SubState = stringPtr("idle")
	w.SubjectNamespace = stringPtr("claude")
	w.SubjectValue = stringPtr("session")
	w.LaunchNonce = stringPtr("nonce")
	a, _, _, room := actorFixture(t, w)

	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.BackgroundTasks, BackgroundTasks: 2}})
	// Stop while the last native task list still contains both tasks.
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))})

	room.mu.Lock()
	defer room.mu.Unlock()
	want := []struct {
		state string
		count int
	}{{"running", 2}, {"stopped", 0}}
	if len(room.rawBodies) != len(want) {
		t.Fatalf("got reports %q, want one running report and one stopped report", room.rawBodies)
	}
	for i, body := range room.rawBodies {
		var report struct {
			State string `json:"state"`
			Count *int   `json:"background_tasks"`
		}
		if err := json.Unmarshal([]byte(body), &report); err != nil {
			t.Fatal(err)
		}
		if report.State != want[i].state || report.Count == nil || *report.Count != want[i].count {
			t.Fatalf("report %s, want state %s with background_tasks %d", body, want[i].state, want[i].count)
		}
	}
}

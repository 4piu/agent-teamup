package worker

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestStopTaskKeepsClaudeQueuedLandingBusy(t *testing.T) {
	a, log := runningLandingActor(t, &landApp{actorApp: &actorApp{}})
	failed := mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Idle, Failed: true, Err: errors.New("first turn failed")}))
	if failed.Worker.Reason == nil {
		t.Fatal("failed turn did not set a reason")
	}
	mustEvent(t, a, landing("current"))
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Busy}))
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "current"}))
	mustEvent(t, a, landing("next"))
	v := mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Idle}))
	if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" {
		t.Fatalf("stopped turn overtook queued landing: %+v", v.Worker)
	}
	if v.Worker.Reason != nil || v.Worker.reasonDetail != nil {
		t.Fatal("successful turn kept the previous failure while the next landing was queued")
	}
	v = mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "next"}))
	if value(v.Worker.SubState) != "busy" {
		t.Fatal("taking queued landing made worker idle")
	}
	v = mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Idle}))
	if value(v.Worker.SubState) != "idle" {
		t.Fatal("queued turn result did not make worker idle")
	}
	if got := log.all(); len(got) != 2 || got[0].id != "current" || got[1].id != "next" || !got[0].started || !got[1].started {
		t.Fatalf("landing reports %+v", got)
	}
}

func TestStopTaskClaudeAdmission(t *testing.T) {
	got, err := admitCommand("running", "busy", "", "stop_task", claudeCapabilityRefusal)
	if err != nil || got != "" {
		t.Fatalf("busy Claude stop refused: %q %v", got, err)
	}
}

func TestStopTaskCommandOutcomesKeepTheAppRunning(t *testing.T) {
	for _, row := range []struct{ name, text, outcome string }{
		{"success", "", "done"},
		{"refused", "Claude Code didn't stop the task: not now.", "failed"},
		{"timeout", "Claude Code didn't confirm that the task stopped.", "failed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := sampleWorker()
			w.State, w.RunSwitch, w.SubState = "running", "run", stringPtr("busy")
			a, _, app, room := actorFixture(t, w)
			if row.text != "" {
				app.err = &adapter.UserActionError{Text: row.text, Err: errors.New(row.name)}
			}
			v := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop-task", "stop_task"))})
			if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" || app.stops != 0 {
				t.Fatalf("stop command changed native state: %+v stops=%d", v.Worker, app.stops)
			}
			room.mu.Lock()
			result := room.results["stop-task"]
			room.mu.Unlock()
			if result.Outcome != row.outcome || result.Text != row.text {
				t.Fatalf("result %+v", result)
			}
			if _, err := a.Handle(context.Background(), appEvent(adapter.Event{Kind: adapter.Idle})); err != nil {
				t.Fatal(err)
			}
		})
	}
}

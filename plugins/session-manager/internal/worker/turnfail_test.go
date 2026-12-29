package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

const failedReason = "Codex's last turn failed."

// A failed turn shows a reason and logs the app's text;
// it stays through the next turn and clears when a later turn ends well.
func TestFailedTurnShowsReasonUntilALaterTurnEndsWell(t *testing.T) {
	var logs, ended []string
	w := runningLimitWorker()
	w.Adapter = "codex-app-server"
	a, store, _, room, _ := autoresumeActor(t, w, func(o *ActorOptions) {
		o.AppName = "Codex"
		o.Log = func(s string) { logs = append(logs, s) }
		o.TurnEnded = func(request, outcome string) { ended = append(ended, request+":"+outcome) }
	})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle, Failed: true, RequestID: "r1", Err: errors.New("the app said no")}})
	if v.Worker.State != "running" || value(v.Worker.SubState) != "idle" || value(v.Worker.Reason) != failedReason {
		t.Fatalf("%+v", v.Worker)
	}
	room.mu.Lock()
	report := room.reports[len(room.reports)-1]
	room.mu.Unlock()
	if value(report.Reason) != failedReason || value(report.ReasonDetail) != "the app said no" {
		t.Fatalf("report lost the turn failure: %+v", report)
	}
	stored, err := store.loadWorker(t.Context(), v.Worker.MemberID)
	if err != nil || stored.reasonDetail != nil {
		t.Fatalf("turn failure detail persisted: %+v, %v", stored, err)
	}
	if len(logs) != 1 || !strings.HasSuffix(logs[0], ": Codex's turn failed: the app said no") {
		t.Fatal(logs)
	}
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	if value(v.Worker.SubState) != "busy" || value(v.Worker.Reason) != failedReason || value(v.Worker.reasonDetail) != "the app said no" {
		t.Fatalf("a new turn started: %+v", v.Worker)
	}
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle, RequestID: "r2"}})
	if value(v.Worker.SubState) != "idle" || v.Worker.Reason != nil || v.Worker.reasonDetail != nil {
		t.Fatalf("%+v", v.Worker)
	}
	if strings.Join(ended, ",") != "r1:failed,r2:completed" {
		t.Fatal(ended)
	}
}

func TestFailedTurnReportsBoundedDetailsAndClearsOnStop(t *testing.T) {
	long := strings.Repeat("界", 3000)
	for _, tc := range []struct {
		name, appName string
		err           error
		note          string
		want          string
	}{
		{name: "code points", appName: "Codex", err: errors.New(long), want: strings.Repeat("界", 1999) + "…"},
		{name: "Copilot note", appName: "GitHub Copilot", note: "couldn't start\r\n\tapp call\x00\u0085", want: "couldn't start\n\tapp call"},
		{name: "no text after stripping controls", appName: "Codex", err: errors.New("\x1b\r")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, _, room, _ := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
				o.AppName = tc.appName
			})
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle, Failed: true, Err: errors.New("previous detail")}})
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle, Failed: true, Err: tc.err, TraceNote: tc.note}})
			room.mu.Lock()
			report := room.reports[len(room.reports)-1]
			room.mu.Unlock()
			if value(report.Reason) != tc.appName+"'s last turn failed." || value(report.ReasonDetail) != tc.want || (report.ReasonDetail == nil) != (tc.want == "") {
				t.Fatalf("got reason %q and detail %q", value(report.Reason), value(report.ReasonDetail))
			}

			// Give even the empty-detail case a detail to clear on stop.
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle, Failed: true, Err: errors.New("failed again")}})
			mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))})
			room.mu.Lock()
			report = room.reports[len(room.reports)-1]
			room.mu.Unlock()
			if report.State != "stopped" || report.Reason != nil || report.ReasonDetail != nil {
				t.Fatalf("stopped report retained the failure: %+v", report)
			}
		})
	}
}

// A sign-in failure stops the worker in needs_you and the mail
// not yet taken is dropped, so the connector holds it.
func TestAuthFailureWhileALandingIsQueuedNeedsYou(t *testing.T) {
	type landed struct{ id, reason string }
	var dropped []landed
	var ended []string
	a, _, app, _, _ := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
		o.Landed = func(id string, started bool, reason string) {
			if !started {
				dropped = append(dropped, landed{id, reason})
			}
		}
		o.TurnEnded = func(request, outcome string) { ended = append(ended, request+":"+outcome) }
	})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	a.queued = map[string]bool{"mail": true}
	app.class = adapter.AuthRequired
	v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, RequestID: "r1", Err: errors.New("Your access token could not be refreshed")}})
	if v.Worker.State != "needs_you" || value(v.Worker.Reason) != "Sign in to Claude Code on this machine, then press Start." {
		t.Fatalf("%+v", v.Worker)
	}
	if len(dropped) != 1 || dropped[0] != (landed{"mail", "Claude Code needs you."}) {
		t.Fatal(dropped)
	}
	if strings.Join(ended, ",") != "r1:failed" {
		t.Fatal(ended)
	}
}

// Only an event that ends a turn is traced as ending one.
func TestTurnEndsAreTracedOnlyForTurnsThatOpened(t *testing.T) {
	var ended []string
	a, _, _, _, _ := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
		o.TurnEnded = func(request, outcome string) { ended = append(ended, request+":"+outcome) }
	})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	// A start-up Idle names no request and follows no Busy: it ends nothing.
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	if len(ended) != 0 {
		t.Fatal(ended)
	}
	// A turn that opened and was limited.
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited, RequestID: "r1"}})
	if strings.Join(ended, ",") != "r1:limited" {
		t.Fatal(ended)
	}
	// An app that exits mid-turn ends that turn as lost, once.
	a, _, _, _, _ = autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
		o.TurnEnded = func(request, outcome string) { ended = append(ended, request+":"+outcome) }
	})
	ended = nil
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	if strings.Join(ended, ",") != ":lost" {
		t.Fatal(ended)
	}
}

// Stopping the worker with a turn open ends it as lost; an Error with no turn open writes no row.
func TestStopWithATurnOpenEndsItLost(t *testing.T) {
	var ended []string
	a, _, app, _, _ := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
		o.TurnEnded = func(request, outcome string) { ended = append(ended, request+":"+outcome) }
	})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	app.class = adapter.AuthRequired
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: errors.New("usage 401")}})
	if len(ended) != 0 {
		t.Fatal("an Error with no turn open wrote a row", ended)
	}
	a, _, _, _, _ = autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
		o.TurnEnded = func(request, outcome string) { ended = append(ended, request+":"+outcome) }
	})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}}) // a later Idle must not end the lost turn again
	if strings.Join(ended, ",") != ":lost" {
		t.Fatal(ended)
	}
}

// A host-initiated stop with a turn open ends it as lost, so the next
// launch's start-up Idle can't end it under the old batch.
func TestHostStopWithATurnOpenEndsItLostOnce(t *testing.T) {
	var ended []string
	a, _, _, _, _ := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
		o.TurnEnded = func(request, outcome string) { ended = append(ended, request+":"+outcome) }
	})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	// Every host stop of the app goes through stopApp; the worker stays running,
	// as it does across a Clear's stop_old and start_app.
	if err := a.stopApp(context.Background(), a.subject()); err != nil {
		t.Fatal(err)
	}
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}}) // the new launch's start-up Idle
	if strings.Join(ended, ",") != ":lost" {
		t.Fatal(ended)
	}
}

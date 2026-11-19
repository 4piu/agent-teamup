package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

const failedReason = "Claude Code's last turn failed. The details are in the host's log."

// U-2 (TF-3, TF-5): a failed turn shows a reason and logs the app's text;
// it stays through the next turn and clears when a later turn ends well.
func TestFailedTurnShowsReasonUntilALaterTurnEndsWell(t *testing.T) {
	var logs, ended []string
	a, _, _, _, _ := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
		o.Log = func(s string) { logs = append(logs, s) }
		o.TurnEnded = func(request, outcome string) { ended = append(ended, request+":"+outcome) }
	})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle, Failed: true, RequestID: "r1", Err: errors.New("the app said no")}})
	if v.Worker.State != "running" || value(v.Worker.SubState) != "idle" || value(v.Worker.Reason) != failedReason {
		t.Fatalf("%+v", v.Worker)
	}
	if len(logs) != 1 || !strings.HasSuffix(logs[0], ": Claude Code's turn failed: the app said no") {
		t.Fatal(logs)
	}
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	if value(v.Worker.SubState) != "busy" || value(v.Worker.Reason) != failedReason {
		t.Fatalf("a new turn started: %+v", v.Worker)
	}
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle, RequestID: "r2"}})
	if value(v.Worker.SubState) != "idle" || v.Worker.Reason != nil {
		t.Fatalf("%+v", v.Worker)
	}
	if strings.Join(ended, ",") != "r1:failed,r2:completed" {
		t.Fatal(ended)
	}
}

// U-2 (TF-2): a sign-in failure stops the worker in needs_you and the mail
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

// TF-5: only an event that ends a turn is traced as ending one.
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

// TF-5: stopping the worker with a turn open ends it as lost; an Error with no turn open writes no row.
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

// TF-5: a host-initiated stop with a turn open ends it as lost, so the next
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

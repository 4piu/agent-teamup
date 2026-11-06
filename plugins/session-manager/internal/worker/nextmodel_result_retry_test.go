package worker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestNextModelResultRetryDoesNotRepeatSwitch(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		for _, retry := range []string{"heartbeat", "connect", "reopen"} {
			t.Run(fmt.Sprintf("%s/refuse=%v", retry, refuse), func(t *testing.T) {
				a, s, app, room := nextModelFixture(t)
				r := &reviewerNextModelRoom{nextModelRoom: room, failResult: true}
				a.room = r
				app.refuse = refuse
				c := modelCommand("change", "second")
				mustEvent(t, a, ActorEvent{Command: &c})
				mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
				o, err := s.loadOutcome(context.Background(), "change")
				wantOutcome := "done"
				wantSets := []string{"second"}
				if refuse {
					wantOutcome = "failed"
					wantSets = append(wantSets, "old")
				}
				if err != nil || o.Outcome != wantOutcome || o.AckedAtUS != nil {
					t.Fatalf("completed native change lost its replayable result: %+v %v", o, err)
				}
				if retry == "reopen" {
					a.Close()
					var err error
					a, err = NewActor(context.Background(), s, "member", app, r, ActorOptions{AppName: "Claude Code", StartApp: func(_ context.Context, w WorkerRecord) (string, error) {
						wantPair := "second"
						if refuse {
							wantPair = "old"
						}
						if value(w.Model) != wantPair {
							return "", fmt.Errorf("startup used %s, want %s", value(w.Model), wantPair)
						}
						return "reopen-nonce", nil
					}})
					if err != nil {
						t.Fatal(err)
					}
					defer a.Close()
					mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "recovery", RestartPolicy: "last_state"}})
				}
				// Failed retries and repeated native Idle must not open the fence.
				mustEvent(t, a, ActorEvent{Connected: true})
				mustEvent(t, a, ActorEvent{Heartbeat: true})
				mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
				if r.idleBeforeDone {
					t.Fatal("idle escaped before result recovery")
				}
				r.failResult = false
				v := mustEvent(t, a, ActorEvent{Heartbeat: retry == "heartbeat", Connected: retry != "heartbeat"})
				if retry == "reopen" {
					if v.Worker.State != "starting" || value(v.Worker.LaunchNonce) != "reopen-nonce" {
						t.Fatalf("lost deferred startup: %+v", v)
					}
					v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "reopen-nonce", RoomJoined: true, Reachable: true}})
				}
				if !r.done || r.idleBeforeDone || value(v.Worker.SubState) != "idle" || v.OperationID != "" {
					t.Fatalf("result recovery failed: done=%v earlyIdle=%v view=%+v", r.done, r.idleBeforeDone, v)
				}
				if _, err := s.loadOperation(context.Background(), "member"); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("completed journal retained: %v", err)
				}
				mustEvent(t, a, ActorEvent{Command: &c})
				mustEvent(t, a, ActorEvent{Heartbeat: true})
				if !reflect.DeepEqual(app.sets, wantSets) {
					t.Fatalf("native switch repeated: %v", app.sets)
				}
			})
		}
	}
}

func TestNextModelResultRecoveryKeepsAnAppStartedTurnBusy(t *testing.T) {
	a, _, app, room := nextModelFixture(t)
	r := &reviewerNextModelRoom{nextModelRoom: room, failResult: true}
	a.room = r
	c := modelCommand("change", "second")
	mustEvent(t, a, ActorEvent{Command: &c})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	r.failResult = false
	v := mustEvent(t, a, ActorEvent{Heartbeat: true})
	if value(v.Worker.SubState) != "busy" || !r.done || r.idleBeforeDone {
		t.Fatalf("recovery lost an app-started turn: %+v", v)
	}
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	if value(v.Worker.SubState) != "idle" || !reflect.DeepEqual(app.sets, []string{"second"}) {
		t.Fatal("turn end failed", v, app.sets)
	}
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	c = modelCommand("later-change", "third")
	mustEvent(t, a, ActorEvent{Command: &c})
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	if value(v.Worker.SubState) != "idle" || value(v.Worker.Model) != "third" {
		t.Fatal("previous result fence affected a later change", v)
	}
}

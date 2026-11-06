package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type reviewerNextModelRoom struct {
	*nextModelRoom
	failResult bool
	idleModels []string
	done       bool
}

func (r *reviewerNextModelRoom) PostCommandResult(ctx context.Context, id string, result teamup.WorkerCommandResult) error {
	if r.failResult {
		return errors.New("room temporarily unavailable")
	}
	if err := r.nextModelRoom.PostCommandResult(ctx, id, result); err != nil {
		return err
	}
	if id == "change" {
		r.done = true
	}
	return nil
}

func (r *reviewerNextModelRoom) PutWorkerReport(ctx context.Context, member string, body json.RawMessage) error {
	var report teamup.WorkerReport
	if err := json.Unmarshal(body, &report); err != nil {
		return err
	}
	if report.State == "running" && value(report.SubState) == "idle" {
		r.idleModels = append(r.idleModels, value(report.Model))
	}
	return r.nextModelRoom.PutWorkerReport(ctx, member, body)
}

func TestNextModelResultDeliveryHoldsNothing(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		for _, retry := range []string{"heartbeat", "connect", "reopen"} {
			t.Run(fmt.Sprintf("%s/refuse=%v", retry, refuse), func(t *testing.T) {
				a, s, app, room := nextModelFixture(t)
				r := &reviewerNextModelRoom{nextModelRoom: room, failResult: true}
				a.room = r
				app.refuse = refuse
				c := modelCommand("change", "second")
				mustEvent(t, a, ActorEvent{Command: &c})
				v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
				wantPair := "second"
				if refuse {
					wantPair = "old"
				}
				if v.OperationID != "" || value(v.Worker.SubState) != "idle" || value(v.Worker.Model) != wantPair || len(r.idleModels) == 0 || r.idleModels[0] != wantPair {
					t.Fatalf("commit/idle blocked by result delivery: %+v reports=%v", v, r.idleModels)
				}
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
				// A completed result holds neither startup nor later commands.
				if retry == "reopen" {
					v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "reopen-nonce", RoomJoined: true, Reachable: true}})
					if v.Worker.State != "running" {
						t.Fatalf("startup blocked: %+v", v)
					}
				}
				stop := cmd("stop", "stop")
				v = mustEvent(t, a, ActorEvent{Command: &stop})
				if v.Worker.State != "stopped" || app.stops != 1 {
					t.Fatalf("result blocked Stop: %+v", v)
				}
				mustEvent(t, a, ActorEvent{Heartbeat: true})
				if r.done {
					t.Fatal("unavailable result unexpectedly acknowledged")
				}
				r.failResult = false
				mustEvent(t, a, ActorEvent{Heartbeat: retry == "heartbeat", Connected: retry != "heartbeat"})
				if !r.done {
					t.Fatal("result was not retried")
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
	if value(v.Worker.SubState) != "busy" || !r.done {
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

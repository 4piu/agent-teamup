package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type restartModelApp struct {
	nativeActorApp
	id      string
	started bool
	applied bool
}

func (a *restartModelApp) ID() string { return a.id }
func (a *restartModelApp) Start(ctx context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	events, err := a.nativeActorApp.Start(ctx, l)
	a.mu.Lock()
	a.started = true
	if a.applied {
		a.nativeModel = "new"
	}
	a.mu.Unlock()
	return events, err
}
func (a *restartModelApp) ReadModel(ctx context.Context, s adapter.Subject) (string, *string, error) {
	a.mu.Lock()
	started := a.started
	a.mu.Unlock()
	if !started {
		return "", nil, errors.New("app is not running")
	}
	return a.nativeActorApp.ReadModel(ctx, s)
}

func TestHostfixPendingModelStartsBeforeRead(t *testing.T) {
	for _, id := range []string{"codex-app-server", "opencode-service"} {
		for _, state := range []string{"applied", "previous", "stopped"} {
			for _, pending := range []string{"set_model", "read_back"} {
				t.Run(id+"/"+state+"/"+pending, func(t *testing.T) {
					ctx := context.Background()
					s, _ := openActorStore(t)
					w := sampleWorker()
					w.Adapter, w.State, w.RunSwitch = id, "running", "run"
					w.SubState, w.Model = stringPtr("idle"), stringPtr("old")
					if state == "stopped" {
						w.State, w.RunSwitch, w.SubState = "stopped", "stopped", nil
					}
					steps := []journalStep{{Step: "snapshot", Status: "done"}, {Step: "set_model", Status: "pending"}}
					if pending == "read_back" {
						steps[1].Status = "done"
						steps = append(steps, journalStep{Step: "read_back", Status: "pending"})
					}
					op := operationRecord{MemberID: w.MemberID, CommandID: "change", Kind: "change_model", Args: json.RawMessage(`{"model":"new","effort":null}`), Phase: "forward", Steps: steps, Snapshot: json.RawMessage(`{"model":"old","effort":null}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
					if err := s.save(ctx, &w, &op); err != nil {
						t.Fatal(err)
					}
					app := &restartModelApp{id: id, applied: state == "applied"}
					room := &actorRoom{}
					a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "App", Wait: func(context.Context, time.Duration) error { return nil }})
					if err != nil {
						t.Fatal(err)
					}
					defer a.Close()
					mustEvent(t, a, ActorEvent{Connected: true})
					v := mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "last_state"}})
					if state != "stopped" {
						if v.Worker.LaunchNonce == nil {
							t.Fatal("restart did not start app", v)
						}
						v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: *v.Worker.LaunchNonce, RoomJoined: true, Reachable: true}})
					}
					room.mu.Lock()
					result := room.results["change"]
					room.mu.Unlock()
					want, model := "failed", "old"
					if state == "applied" {
						want, model = "done", "new"
					}
					if result.Outcome != want || value(v.Worker.Model) != model || v.OperationID != "" {
						t.Fatal(result, v)
					}
					if state == "stopped" && app.started {
						t.Fatal("started a stopped worker")
					}
				})
			}
		}
	}
}

func TestHostfixAutocompactUsesLastHostReport(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	app, room := &failingCatalogApp{}, &hostRoom{}
	h, err := NewHost(ctx, s, room, func(ctx context.Context, w WorkerRecord) (*Actor, error) {
		return newActor(ctx, s, w, app, room, ActorOptions{AppName: "Claude Code"})
	}, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
		t.Fatal("unexpected reserve")
		return WorkerRecord{}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	report := teamup.HostCapabilityReport{Adapters: []teamup.AdapterCapabilities{{Adapter: w.Adapter, Autocompact: &teamup.AutocompactRange{Min: 100, Max: 200}}}}
	if err := h.Connect(ctx, report); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct{ input, outcome, text string }{{`150`, "done", "Applies when the worker next starts."}, {`201`, "refused", "The auto-compact limit for Claude Code must be between 100 and 200 tokens."}, {`"auto"`, "done", "Applies when the worker next starts."}} {
		c := cmd(string(rune('a'+i)), "change_autocompact")
		c.Args = json.RawMessage(`{"autocompact":` + tc.input + `}`)
		if err := h.Dispatch(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := h.flush(ctx); err != nil {
			t.Fatal(err)
		}
		room.mu.Lock()
		result := room.results[c.ID]
		room.mu.Unlock()
		if result.Outcome != tc.outcome || result.Text != tc.text {
			t.Fatal(result)
		}
	}
	if app.reads != 0 {
		t.Fatal("native reads", app.reads)
	}
}

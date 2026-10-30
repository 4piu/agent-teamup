package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"testing"
	"time"
)

type resumedCodexApp struct{ actorApp }

func (*resumedCodexApp) ID() string { return "codex-app-server" }
func TestResumedNativeStateSurvivesConnectorJoin(t *testing.T) {
	for _, path := range []string{"start", "create", "add_existing", "clear", "server_start", "recovery"} {
		for _, first := range []string{"busy", "join"} {
			t.Run(path+"/"+first, func(t *testing.T) {
				w := sampleWorker()
				w.Adapter = "codex-app-server"
				w.SubjectNamespace = stringPtr("codex")
				w.SubjectValue = stringPtr("123e4567-e89b-12d3-a456-426614174000")
				if path == "clear" || path == "recovery" || path == "server_start" {
					w.RunSwitch = "run"
					w.State = "running"
					w.SubState = stringPtr("idle")
				}
				s, _ := openActorStore(t)
				room := &actorRoom{}
				app := &resumedCodexApp{}
				opts := ActorOptions{AppName: "Codex", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }}
				var a *Actor
				var err error
				if path == "create" || path == "add_existing" {
					a, err = NewReservedActor(context.Background(), s, w, app, room, opts)
				} else {
					if err = s.save(context.Background(), &w, nil); err != nil {
						t.Fatal(err)
					}
					a, err = NewActor(context.Background(), s, w.MemberID, app, room, opts)
				}
				if err != nil {
					t.Fatal(err)
				}
				defer a.Close()
				mustEvent(t, a, ActorEvent{Connected: true})
				if path == "server_start" || path == "recovery" {
					mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: path, RestartPolicy: "last_state"}})
				} else {
					c := cmd("launch", path)
					if path == "add_existing" {
						c.Args = []byte(`{"conversation":"existing"}`)
					}
					mustEvent(t, a, ActorEvent{Command: &c})
				}
				busy := ActorEvent{App: &adapter.Event{Kind: adapter.Busy}}
				join := ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}}
				if first == "busy" {
					mustEvent(t, a, busy)
					mustEvent(t, a, join)
				} else {
					mustEvent(t, a, join)
					mustEvent(t, a, busy)
				}
				v := mustEvent(t, a, ActorEvent{})
				if v.OperationID != "" || v.Worker.State != "running" || value(v.Worker.SubState) != "busy" {
					t.Fatalf("native state lost: %+v", v)
				}
				stop := cmd("stop-task", "stop_task")
				mustEvent(t, a, ActorEvent{Command: &stop})
				room.mu.Lock()
				result := room.results[stop.ID]
				room.mu.Unlock()
				if result.Outcome != "done" {
					t.Fatalf("active task not stopped: %+v", result)
				}
				// The latest observation wins even when a turn ends before a duplicate join.
				mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
				mustEvent(t, a, join)
				v = mustEvent(t, a, ActorEvent{})
				if value(v.Worker.SubState) != "idle" {
					t.Fatal(v)
				}
			})
		}
	}
}

type capabilityCheckingApp struct {
	resumedCodexApp
	t     *testing.T
	stall bool
}

func (a *capabilityCheckingApp) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	d, ok := ctx.Deadline()
	if !ok || time.Until(d) > 15*time.Second {
		return adapter.Capabilities{}, fmt.Errorf("command capability read has no 15s bound")
	}
	if a.stall {
		<-ctx.Done()
		return adapter.Capabilities{}, ctx.Err()
	}
	return adapter.Capabilities{Compact: true, AbortTurn: true, ChangeModel: true, Models: []adapter.ModelChoice{{Model: "new"}}, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}, nil
}
func (a *capabilityCheckingApp) SetModel(context.Context, adapter.Subject, string, adapter.Effort) error {
	return nil
}
func (a *capabilityCheckingApp) ReadModel(context.Context, adapter.Subject) (string, adapter.Effort, error) {
	return "new", nil, nil
}
func TestCommandCapabilityPathsAreBounded(t *testing.T) {
	for _, kind := range []string{"compact", "stop_task", "change_model", "change_autocompact"} {
		t.Run(kind, func(t *testing.T) {
			w := sampleWorker()
			w.Adapter = "codex-app-server"
			w.State = "running"
			w.RunSwitch = "run"
			w.SubState = stringPtr("idle")
			w.Model = stringPtr("old")
			if kind == "stop_task" {
				w.SubState = stringPtr("busy")
			}
			s, _ := openActorStore(t)
			if err := s.save(context.Background(), &w, nil); err != nil {
				t.Fatal(err)
			}
			room := &actorRoom{}
			a, err := NewActor(context.Background(), s, w.MemberID, &capabilityCheckingApp{t: t}, room, ActorOptions{AppName: "Codex"})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			mustEvent(t, a, ActorEvent{Connected: true})
			c := cmd("bounded-command", kind)
			if kind == "change_model" {
				c.Args = []byte(`{"model":"new","effort":null}`)
			}
			if kind == "change_autocompact" {
				c.Args = []byte(`{"autocompact":200000}`)
			}
			mustEvent(t, a, ActorEvent{Command: &c})
			room.mu.Lock()
			result := room.results[c.ID]
			room.mu.Unlock()
			if result.Outcome != "done" {
				t.Fatalf("bounded path failed: %+v", result)
			}
		})
	}
}
func TestActorCommandCapabilityExpiryReleasesActor(t *testing.T) {
	w := sampleWorker()
	w.Adapter = "codex-app-server"
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	a, err := NewActor(context.Background(), s, w.MemberID, &capabilityCheckingApp{t: t, stall: true}, &actorRoom{}, ActorOptions{AppName: "Codex"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c := cmd("stalled-limit", "change_autocompact")
	c.Args = []byte(`{"autocompact":200000}`)
	started := time.Now()
	_, err = a.Handle(context.Background(), ActorEvent{Command: &c})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled lookup: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 17*time.Second {
		t.Fatalf("read exceeded bound: %s", elapsed)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := a.Handle(ctx, ActorEvent{Connected: true}); err != nil {
		t.Fatalf("actor still blocked: %v", err)
	}
}

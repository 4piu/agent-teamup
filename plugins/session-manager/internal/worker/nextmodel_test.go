package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// This app records native effects independently of the actor's reported pair.
type nextModelApp struct {
	*actorApp
	model            string
	sets             []string
	selfTurn, refuse bool
	reads            int
}

func (n *nextModelApp) Capabilities(context.Context) (adapter.Capabilities, error) {
	n.reads++
	return adapter.Capabilities{ChangeModel: true, AbortTurn: true, RemoveOptions: []string{"keep"}, Models: []adapter.ModelChoice{{Model: "old"}, {Model: "second"}, {Model: "third"}}}, nil
}
func (n *nextModelApp) SetModel(_ context.Context, _ adapter.Subject, model string, _ *string) error {
	if n.selfTurn {
		n.selfTurn = false
		return &claude.ControllerError{DefiniteNoEffect: true, Cause: claude.ErrNotIdle}
	}
	n.sets = append(n.sets, model)
	if n.refuse && model != "old" {
		return errors.New("refused")
	}
	n.model = model
	return nil
}
func (n *nextModelApp) ReadModel(context.Context, adapter.Subject) (string, *string, error) {
	return n.model, nil, nil
}

func nextModelFixture(t *testing.T) (*Actor, *HostStore, *nextModelApp, *actorRoom) {
	t.Helper()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.State, w.RunSwitch, w.SubState, w.Model = "running", "run", stringPtr("busy"), stringPtr("old")
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	n := &nextModelApp{actorApp: &actorApp{}, model: "old"}
	r := &actorRoom{}
	a, err := NewActor(context.Background(), s, w.MemberID, n, r, ActorOptions{
		Now: time.Now, Wait: func(context.Context, time.Duration) error { return nil },
		AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, s, n, r
}
func modelCommand(id, model string) teamup.HostCommand {
	c := cmd(id, "change_model")
	c.Args, _ = json.Marshal(map[string]any{"model": model, "effort": nil})
	return c
}

func TestNextModelWaitsWithoutOperationAndReportsDoneBeforeIdle(t *testing.T) {
	a, s, n, r := nextModelFixture(t)
	c := modelCommand("change", "second")
	v := mustEvent(t, a, ActorEvent{Command: &c})
	if v.OperationID != "" || len(n.sets) != 0 || n.reads != 1 {
		t.Fatalf("waiting change ran native effect or missed fresh validation: %+v %+v", v, n)
	}
	if _, err := s.loadOutcome(context.Background(), c.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("waiting command ended: %v", err)
	}
	if _, err := s.loadOperation(context.Background(), "member"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("waiting change persisted an operation: %v", err)
	}
	// A duplicate delivery must leave the original request waiting.
	mustEvent(t, a, ActorEvent{Command: &c})
	if n.reads != 1 {
		t.Fatal("duplicate revalidated")
	}
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	if value(v.Worker.Model) != "second" || value(v.Worker.SubState) != "idle" || n.model != "second" {
		t.Fatalf("did not apply at turn end: %+v", v)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.results[c.ID].Outcome != "done" {
		t.Fatal(r.results)
	}
	for _, report := range r.reports {
		if value(report.SubState) == "idle" && value(report.Model) != "second" {
			t.Fatal("old model reported idle", report)
		}
	}
}

// A-7: the reference below models user-visible state only; it neither invokes
// actor admission helpers nor inspects the actor's waiting-change fields.
func TestNextModelReferenceModel(t *testing.T) {
	for seed := int64(0); seed < 32; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			a, s, n, _ := nextModelFixture(t)
			rng := rand.New(rand.NewSource(seed))
			pair, sub, state, waiting := "old", "busy", "running", ""
			pendingPair := ""
			want := map[string]outcomeRecord{}
			failWaiting := func(text string) {
				if waiting != "" {
					want[waiting] = outcomeRecord{Outcome: "failed", Text: text}
					waiting = ""
				}
			}
			for i := 0; i < 60; i++ {
				id := fmt.Sprintf("c-%d", i)
				event := rng.Intn(11)
				// Each history begins with a held change, then explores orderings.
				if i == 0 {
					event = 0
				}
				switch event {
				case 0, 1, 2, 3:
					model := []string{"second", "third", pair, "missing"}[event]
					failWaiting("Replaced by a later model change.")
					c := modelCommand(id, model)
					mustEvent(t, a, ActorEvent{Command: &c})
					if model == pair {
						want[id] = outcomeRecord{Outcome: "done"}
					} else if model == "missing" {
						want[id] = outcomeRecord{Outcome: "refused", Text: "Claude Code doesn't offer the model missing. Choose one of the models it lists."}
					} else if sub == "busy" {
						waiting, pendingPair = id, model
					} else {
						pair = model
						want[id] = outcomeRecord{Outcome: "done"}
					}
				case 4, 5, 6:
					self := event == 5 && waiting != ""
					refuse := event == 6 && waiting != ""
					n.selfTurn, n.refuse = self, refuse
					mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
					if !self {
						sub = "idle"
						if waiting != "" {
							if refuse {
								want[waiting] = outcomeRecord{Outcome: "failed", Text: "The app didn't confirm the change."}
							} else {
								pair = pendingPair
								want[waiting] = outcomeRecord{Outcome: "done"}
							}
							waiting = ""
						}
					}
					n.refuse = false
				case 7:
					c := cmd(id, "stop_task")
					mustEvent(t, a, ActorEvent{Command: &c})
					if sub == "busy" {
						want[id] = outcomeRecord{Outcome: "done"}
					} else {
						want[id] = outcomeRecord{Outcome: "refused", Text: "The worker has no task running."}
					}
				case 8:
					mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
					sub = "busy"
				case 9, 10:
					// Stop and exit occur after a useful prefix, so histories cover
					// several replacements and turn boundaries before termination.
					if i < 20 {
						continue
					}
					failWaiting("The model wasn't changed because the worker stopped before its turn ended.")
					if event == 9 {
						c := cmd(id, "stop")
						mustEvent(t, a, ActorEvent{Command: &c})
						want[id] = outcomeRecord{Outcome: "done"}
						state = "stopped"
					} else {
						mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
						state = "recovering"
					}
					sub = ""
				}
				v := mustEvent(t, a, ActorEvent{})
				if v.OperationID != "" || v.Worker.State != state || value(v.Worker.SubState) != sub || value(v.Worker.Model) != pair {
					t.Fatalf("seed=%d step=%d event=%d view=%+v want=%s/%s/%s", seed, i, event, v, state, sub, pair)
				}
				for cid, expected := range want {
					got, err := s.loadOutcome(context.Background(), cid)
					if err != nil || got.Outcome != expected.Outcome || got.Text != expected.Text {
						t.Fatalf("step=%d command=%s got=%+v err=%v want=%+v", i, cid, got, err, expected)
					}
				}
				if waiting != "" {
					if _, err := s.loadOutcome(context.Background(), waiting); !errors.Is(err, sql.ErrNoRows) {
						t.Fatalf("waiting command ended: %v", err)
					}
				}
				if state != "running" {
					break
				}
			}
		})
	}
}

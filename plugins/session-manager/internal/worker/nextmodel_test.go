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

type nextModelRoom struct {
	actorRoom
	order []string
}

func (r *nextModelRoom) PutWorkerReport(ctx context.Context, member string, raw json.RawMessage) error {
	if err := r.actorRoom.PutWorkerReport(ctx, member, raw); err != nil {
		return err
	}
	var report teamup.WorkerReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.order = append(r.order, "report:"+value(report.SubState))
	return nil
}
func (r *nextModelRoom) PostCommandResult(ctx context.Context, id string, result teamup.WorkerCommandResult) error {
	if err := r.actorRoom.PostCommandResult(ctx, id, result); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.order = append(r.order, id+":"+result.Outcome)
	return nil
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
	if n.refuse {
		n.refuse = false
		return errors.New("refused")
	}
	n.model = model
	return nil
}
func (n *nextModelApp) ReadModel(context.Context, adapter.Subject) (string, *string, error) {
	return n.model, nil, nil
}

func nextModelFixture(t *testing.T) (*Actor, *HostStore, *nextModelApp, *nextModelRoom) {
	t.Helper()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.State, w.RunSwitch, w.SubState, w.Model = "running", "run", stringPtr("busy"), stringPtr("old")
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	n := &nextModelApp{actorApp: &actorApp{}, model: "old"}
	r := &nextModelRoom{}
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

func TestNextModelWaitsWithoutOperationAndCommitsPairBeforeIdle(t *testing.T) {
	a, s, n, r := nextModelFixture(t)
	failed := mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Idle, Failed: true, Err: errors.New("first turn failed")}))
	if failed.Worker.Reason == nil {
		t.Fatal("failed turn did not set a reason")
	}
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Busy}))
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
	r.mu.Lock()
	beforeIdle := len(r.reports)
	r.mu.Unlock()
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	if value(v.Worker.Model) != "second" || value(v.Worker.SubState) != "idle" || n.model != "second" {
		t.Fatalf("did not apply at turn end: %+v", v)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.results[c.ID].Outcome != "done" {
		t.Fatal(r.results)
	}
	for _, report := range r.reports[beforeIdle:] {
		if value(report.SubState) == "idle" && value(report.Model) != "second" {
			t.Fatal("old model reported idle", report)
		}
	}
	report := r.reports[len(r.reports)-1]
	if report.Reason != nil || report.ReasonDetail != nil {
		t.Fatal("successful turn kept the previous failure after the model was confirmed")
	}
}

func TestNextModelOtherCommandsAndAbnormalEnds(t *testing.T) {
	for _, end := range []string{"stop", "remove", "exit", "limited", "needs_you"} {
		t.Run(end, func(t *testing.T) {
			a, s, n, _ := nextModelFixture(t)
			c := modelCommand("change", "second")
			mustEvent(t, a, ActorEvent{Command: &c})
			limit := cmd("limit", "change_autocompact")
			limit.Args = json.RawMessage(`{"autocompact":"auto"}`)
			mustEvent(t, a, ActorEvent{Command: &limit})
			if o, err := s.loadOutcome(context.Background(), "limit"); err != nil || o.Outcome != "done" {
				t.Fatalf("autocompact blocked: %+v %v", o, err)
			}
			switch end {
			case "stop", "remove":
				c := cmd("end", end)
				mustEvent(t, a, ActorEvent{Command: &c})
				if o, err := s.loadOutcome(context.Background(), "end"); err != nil || o.Outcome != "done" {
					t.Fatalf("%s blocked: %+v %v", end, o, err)
				}
			case "exit":
				mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
			case "limited":
				mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
			case "needs_you":
				n.class = adapter.AuthRequired
				mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: errors.New("auth")}})
			}
			o, err := s.loadOutcome(context.Background(), "change")
			if err != nil || o.Outcome != "failed" || o.Text != "The model wasn't changed because the worker stopped before its turn ended." || n.model != "old" || len(n.sets) != 0 {
				t.Fatalf("end=%s got=%+v %v native=%+v", end, o, err, n)
			}
		})
	}
}

func TestNextModelClaudeQueuedLandingIsNotTurnEnd(t *testing.T) {
	a, s, n, _ := nextModelFixture(t)
	c := modelCommand("change", "second")
	mustEvent(t, a, ActorEvent{Command: &c})
	// The actor owns this map; install the fixture before driving the next event.
	// No timers or app event channel are active in this fixture.
	a.queued = map[string]bool{"landing": true}
	v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	if value(v.Worker.SubState) != "busy" || len(n.sets) != 0 {
		t.Fatal("queued landing lost its busy fence", v)
	}
	if _, err := s.loadOutcome(context.Background(), "change"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("held change ended", err)
	}
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Taken, RequestID: "landing"}})
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	if value(v.Worker.Model) != "second" || value(v.Worker.SubState) != "idle" {
		t.Fatal(v)
	}
}

func TestNextModelWaitingIsLostOnHostRestart(t *testing.T) {
	a, s, n, r := nextModelFixture(t)
	c := modelCommand("change", "second")
	mustEvent(t, a, ActorEvent{Command: &c})
	a.Close()
	// Room expiration owns the unknown result. The host has no operation to
	// resume or outcome to replay and must retain the stored old pair.
	b, err := NewActor(context.Background(), s, "member", n, r, ActorOptions{AppName: "Claude Code"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	v := mustEvent(t, b, ActorEvent{Connected: true})
	if value(v.Worker.Model) != "old" || v.OperationID != "" || len(n.sets) != 0 {
		t.Fatal(v)
	}
	if _, err := s.loadOutcome(context.Background(), "change"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("host invented outcome for lost waiting change", err)
	}
}

// The reference below models user-visible state only; it neither invokes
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

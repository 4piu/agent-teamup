package worker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"testing"
	"time"
)

type nativeActorApp struct {
	actorApp
	nativeEvents chan adapter.Event
	launches     []adapter.Launch
	nativeModel  string
	nativeEffort *string
	settings     []string
	models       []adapter.ModelChoice
	mismatch     bool
}

func (n *nativeActorApp) Start(_ context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.launches = append(n.launches, l)
	n.nativeEvents = make(chan adapter.Event, 8)
	if l.Model != "" {
		n.nativeModel = l.Model
		n.nativeEffort = l.Effort
	}
	return n.nativeEvents, nil
}
func (n *nativeActorApp) ReadModel(context.Context, adapter.Subject) (string, *string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.nativeModel, n.nativeEffort, nil
}
func (n *nativeActorApp) SetModel(_ context.Context, _ adapter.Subject, model string, effort *string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings = append(n.settings, model)
	if !n.mismatch {
		n.nativeModel = model
		n.nativeEffort = effort
	}
	return nil
}
func (n *nativeActorApp) Capabilities(context.Context) (adapter.Capabilities, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return adapter.Capabilities{ChangeModel: true, Models: append([]adapter.ModelChoice(nil), n.models...)}, nil
}

func TestClaudePendingModelRestartWaitsForJoinedOldPair(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "run", true: "stopped"}[stopped], func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			w := sampleWorker()
			w.RunSwitch = "run"
			w.State = "running"
			w.SubState = stringPtr("idle")
			w.Model = stringPtr("old")
			w.SubjectNamespace = stringPtr("claude-code-session-v1")
			w.SubjectValue = stringPtr("12345678-1234-4234-8234-123456789012")
			if stopped {
				w.RunSwitch = "stopped"
				w.State = "stopped"
				w.SubState = nil
			}
			op := operationRecord{MemberID: w.MemberID, CommandID: "change", Kind: "change_model", Args: json.RawMessage(`{"model":"new","effort":null}`), Phase: "forward", Steps: []journalStep{{Step: "snapshot", Status: "done"}, {Step: "set_model", Status: "done"}, {Step: "read_back", Status: "pending"}}, Snapshot: json.RawMessage(`{"model":"old","effort":null}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
			if err := s.save(ctx, &w, &op); err != nil {
				t.Fatal(err)
			}
			app := &nativeActorApp{nativeModel: "old"}
			room := &actorRoom{}
			a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code", Wait: func(context.Context, time.Duration) error { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			mustEvent(t, a, ActorEvent{Connected: true})
			v := mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "recovery", RestartPolicy: "last_state"}})
			if !stopped {
				if v.Worker.LaunchNonce == nil || len(*v.Worker.LaunchNonce) != 64 {
					t.Fatal(v)
				}
				room.mu.Lock()
				_, done := room.results["change"]
				room.mu.Unlock()
				if done {
					t.Fatal("resolved before authenticated join")
				}
				mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: *v.Worker.LaunchNonce, RoomJoined: true, Reachable: true}})
			}
			room.mu.Lock()
			result := room.results["change"]
			room.mu.Unlock()
			if result.Outcome != "failed" || result.Text != "The host restarted during this command." {
				t.Fatal(result)
			}
			app.mu.Lock()
			defer app.mu.Unlock()
			if len(app.settings) != 0 {
				t.Fatal("undid a setting lost with the process", app.settings)
			}
			if stopped && len(app.launches) != 0 {
				t.Fatal("started a stopped worker")
			}
			if !stopped && (len(app.launches) != 1 || app.launches[0].Model != "old") {
				t.Fatal(app.launches)
			}
		})
	}
}

func TestModelFreshListRefusesBeforeNativeEffectAndConfirmsPair(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.RunSwitch = "run"
	w.State = "running"
	w.SubState = stringPtr("idle")
	w.Model = stringPtr("old")
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	app := &nativeActorApp{nativeModel: "old", models: []adapter.ModelChoice{{Model: "new", Efforts: []string{"high"}}}}
	room := &actorRoom{}
	a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c := cmd("invalid", "change_model")
	c.Args = json.RawMessage(`{"model":"new","effort":"low"}`)
	mustEvent(t, a, ActorEvent{Command: &c})
	room.mu.Lock()
	r := room.results[c.ID]
	room.mu.Unlock()
	if r.Outcome != "refused" || r.Text != "Choose an effort level for this model." || len(app.settings) != 0 {
		t.Fatal(r, app.settings)
	}
	c = cmd("valid", "change_model")
	c.Args = json.RawMessage(`{"model":"new","effort":"high"}`)
	v := mustEvent(t, a, ActorEvent{Command: &c})
	room.mu.Lock()
	r = room.results[c.ID]
	room.mu.Unlock()
	if r.Outcome != "done" || value(v.Worker.Model) != "new" || value(v.Worker.Effort) != "high" {
		t.Fatal(r, v)
	}
}

func TestModelNoConfirmationRestoresSnapshot(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.RunSwitch = "run"
	w.State = "running"
	w.SubState = stringPtr("idle")
	w.Model = stringPtr("old")
	s.save(ctx, &w, nil)
	app := &nativeActorApp{nativeModel: "old", models: []adapter.ModelChoice{{Model: "new"}}, mismatch: true}
	room := &actorRoom{}
	a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code", Wait: func(_ context.Context, d time.Duration) error {
		if d == 100*time.Millisecond {
			return errors.New("confirmation timer")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c := cmd("timeout", "change_model")
	c.Args = json.RawMessage(`{"model":"new","effort":null}`)
	v := mustEvent(t, a, ActorEvent{Command: &c})
	room.mu.Lock()
	r := room.results[c.ID]
	room.mu.Unlock()
	if r.Outcome != "failed" || r.Text != "The app didn't confirm the change." || value(v.Worker.Model) != "old" {
		t.Fatal(r, v)
	}
	if len(app.settings) != 2 || app.settings[0] != "new" || app.settings[1] != "old" {
		t.Fatal("snapshot was not restored", app.settings)
	}
}

type failingCatalogApp struct {
	nativeActorApp
	reads int
	err   error
}

func (a *failingCatalogApp) Capabilities(context.Context) (adapter.Capabilities, error) {
	a.reads++
	if a.err != nil {
		return adapter.Capabilities{}, a.err
	}
	return adapter.Capabilities{}, errors.New("probe unavailable")
}

type staticControlApp struct {
	failingCatalogApp
	effects []string
}

func (*staticControlApp) Static() adapter.Capabilities {
	return adapter.Capabilities{Compact: true, AbortTurn: true, ChangeModel: true, RemoveOptions: []string{"keep"}}
}
func (a *staticControlApp) Compact(context.Context, adapter.Subject) error {
	a.effects = append(a.effects, "compact")
	return nil
}
func (a *staticControlApp) AbortTurn(context.Context, adapter.Subject) error {
	a.effects = append(a.effects, "stop_task")
	return nil
}
func TestStaticControlsDoNotReadFailingModelCatalog(t *testing.T) {
	for _, kind := range []string{"compact", "stop_task", "change_model"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			w := sampleWorker()
			w.State, w.RunSwitch = "running", "run"
			w.SubState, w.Model = stringPtr("idle"), stringPtr("old")
			if kind == "stop_task" {
				w.SubState = stringPtr("busy")
			}
			if err := s.save(ctx, &w, nil); err != nil {
				t.Fatal(err)
			}
			app := &staticControlApp{}
			room := &actorRoom{}
			a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "OpenCode"})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			c := cmd(kind, kind)
			if kind == "change_model" {
				c.Args = json.RawMessage(`{"model":"new","effort":null}`)
			}
			mustEvent(t, a, ActorEvent{Command: &c})
			room.mu.Lock()
			defer room.mu.Unlock()
			result := room.results[c.ID]
			if kind == "change_model" {
				if result.Outcome != "refused" || result.Text != "OpenCode isn't available because its models couldn't be read." || app.reads != 1 || len(app.effects) != 0 || len(app.settings) != 0 {
					t.Fatal(result, app.reads, app.effects, app.settings)
				}
			} else if result.Outcome != "done" || app.reads != 0 || len(app.effects) != 1 || app.effects[0] != kind {
				t.Fatal(result, app.reads, app.effects)
			}
		})
	}
}

func TestModelCatalogFailureHasExactRefusalAndNoEffect(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"other failure", nil, "Claude Code isn't available because its models couldn't be read."},
		{"signed out", adapter.ErrSignedOut, "Claude Code isn't signed in. Sign in to Claude Code, then try again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			w := sampleWorker()
			w.State = "running"
			w.RunSwitch = "run"
			w.SubState = stringPtr("idle")
			w.Model = stringPtr("old")
			if err := s.save(ctx, &w, nil); err != nil {
				t.Fatal(err)
			}
			app := &failingCatalogApp{err: tc.err}
			room := &actorRoom{}
			a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code"})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			c := cmd("change", "change_model")
			c.Args = json.RawMessage(`{"model":"new","effort":null}`)
			v := mustEvent(t, a, ActorEvent{Command: &c})
			room.mu.Lock()
			defer room.mu.Unlock()
			if r := room.results[c.ID]; r.Outcome != "refused" || r.Text != tc.want {
				t.Fatal(r)
			}
			if app.reads != 1 || len(app.settings) != 0 || v.OperationID != "" || value(v.Worker.Model) != "old" {
				t.Fatal(app.reads, app.settings, v)
			}
		})
	}
}
func TestUnchangedModelPairCompletesWithoutNativeCallOrJournal(t *testing.T) {
	for _, effort := range []*string{nil, stringPtr("high")} {
		t.Run(value(effort), func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			w := sampleWorker()
			w.State = "running"
			w.RunSwitch = "run"
			w.SubState = stringPtr("idle")
			w.Model = stringPtr("old")
			w.Effort = effort
			if err := s.save(ctx, &w, nil); err != nil {
				t.Fatal(err)
			}
			// Both a native probe and a write to operation are forbidden for this no-op.
			if _, err := s.db.Exec(`CREATE TRIGGER forbid_noop_operation BEFORE INSERT ON operation BEGIN SELECT RAISE(ABORT,'no-op wrote an operation'); END`); err != nil {
				t.Fatal(err)
			}
			app := &failingCatalogApp{}
			room := &actorRoom{}
			a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code"})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			raw, _ := json.Marshal(map[string]any{"model": "old", "effort": effort})
			c := cmd("noop", "change_model")
			c.Args = raw
			v := mustEvent(t, a, ActorEvent{Command: &c})
			room.mu.Lock()
			defer room.mu.Unlock()
			if r := room.results[c.ID]; r.Outcome != "done" || r.Text != "" {
				t.Fatal(r)
			}
			if app.reads != 0 || len(app.settings) != 0 || v.OperationID != "" || value(v.Worker.Model) != "old" || !equalEffort(v.Worker.Effort, effort) {
				t.Fatal(app.reads, app.settings, v)
			}
		})
	}
}

func (*nativeActorApp) Static() adapter.Capabilities {
	return adapter.Capabilities{ChangeModel: true, RemoveOptions: []string{"keep"}}
}
func (*nativeActorApp) Candidates(context.Context) ([]adapter.Candidate, error) {
	return []adapter.Candidate{}, nil
}

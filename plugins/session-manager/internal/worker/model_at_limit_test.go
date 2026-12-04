package worker

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

type limitModelApp struct {
	nativeActorApp
	catalogReads int
	modelReads   int
	landings     []string
	landedModels []string
	onSetModel   func(context.Context) error
}

func (app *limitModelApp) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	app.catalogReads++
	return app.nativeActorApp.Capabilities(ctx)
}

func (app *limitModelApp) ReadModel(ctx context.Context, subject adapter.Subject) (string, *string, error) {
	app.modelReads++
	return app.nativeActorApp.ReadModel(ctx, subject)
}

func (app *limitModelApp) SetModel(ctx context.Context, subject adapter.Subject, model string, effort *string) error {
	if app.onSetModel != nil {
		if err := app.onSetModel(ctx); err != nil {
			return err
		}
	}
	return app.nativeActorApp.SetModel(ctx, subject, model, effort)
}

func (app *limitModelApp) Land(_ context.Context, _, prompt string) error {
	app.landings = append(app.landings, prompt)
	app.landedModels = append(app.landedModels, app.nativeModel)
	return nil
}

func limitModelFixture(t *testing.T, mismatch bool, policy string) (*Actor, *HostStore, *limitModelApp, *actorClock, ActorView) {
	t.Helper()
	ctx := context.Background()
	store, _ := openActorStore(t)
	worker := runningLimitWorker()
	worker.Model = stringPtr("old")
	if err := store.save(ctx, &worker, nil); err != nil {
		t.Fatal(err)
	}
	app := &limitModelApp{nativeActorApp: nativeActorApp{
		nativeModel: "old",
		models:      []adapter.ModelChoice{{Model: "new", Efforts: []string{"high"}}},
		mismatch:    mismatch,
	}}
	clock := &actorClock{now: time.Now()}
	actor, err := NewActor(ctx, store, worker.MemberID, app, &actorRoom{}, ActorOptions{
		Now: clock.Now, Timer: clock.Timer, AppName: "Claude Code",
		LimitResumePolicy: func() string { return policy },
		Wait: func(_ context.Context, delay time.Duration) error {
			if delay == 100*time.Millisecond {
				return errors.New("fake read-back never matched")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(actor.Close)
	view := mustEvent(t, actor, ActorEvent{App: &adapter.Event{
		Kind: adapter.Limited, ResetAt: clock.Now().Add(time.Minute),
	}})
	return actor, store, app, clock, view
}

func assertLimitModelOutcome(t *testing.T, store *HostStore, id, outcome, message string) {
	t.Helper()
	got, err := store.loadOutcome(context.Background(), id)
	if err != nil || got.Outcome != outcome || got.Text != message {
		t.Fatalf("%s outcome = %+v, err = %v; want %q, %q", id, got, err, outcome, message)
	}
}

func TestChangeModelAtLimitResumesLiveProcess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		turnEnd adapter.EventKind
	}{{"resumes", adapter.Idle}, {"limited again", adapter.Limited}} {
		t.Run(tc.name, func(t *testing.T) {
			a, store, app, clock, _ := limitModelFixture(t, false, settings.LimitResumeAlways)
			mail := ActorEvent{Landing: &Landing{Nonce: "nonce", RequestID: "held", Prompt: "held mail"}}
			if _, err := a.Handle(context.Background(), mail); err == nil {
				t.Fatal("host accepted mail during the limit wait")
			}

			change := cmd("change", "change_model")
			change.Args = []byte(`{"model":"new","effort":"high"}`)
			ctx := context.Background()
			// Insert Try now while the native switch is still running. A
			// separately posted resume would run after this queued command.
			app.onSetModel = func(ctx context.Context) error {
				_, err := a.post(ctx, ActorEvent{Command: ptrCommand(cmd("try", "start"))})
				return err
			}
			v := mustEvent(t, a, ActorEvent{Command: &change})
			mustEvent(t, a, ActorEvent{})
			assertLimitModelOutcome(t, store, "try", "refused", "The worker is already running.")
			assertLimitModelOutcome(t, store, change.ID, "done", "")
			saved, err := store.loadWorker(ctx, change.MemberID)
			if err != nil || value(saved.Model) != "new" || value(saved.Effort) != "high" {
				t.Fatalf("saved pair = %q/%q, err = %v", value(saved.Model), value(saved.Effort), err)
			}
			if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" ||
				!reflect.DeepEqual(app.settings, []string{"new"}) || app.catalogReads != 1 || app.modelReads != 1 ||
				!reflect.DeepEqual(app.landings, []string{limitResumeNote}) ||
				!reflect.DeepEqual(app.landedModels, []string{"new"}) || len(app.launches) != 0 {
				t.Fatalf("resume state = %s/%s, writes = %v, reads = %d/%d, landings = %v/%v, launches = %d",
					v.Worker.State, value(v.Worker.SubState), app.settings, app.catalogReads, app.modelReads,
					app.landings, app.landedModels, len(app.launches))
			}
			reset := clock.Now().Add(2 * time.Minute)
			v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: tc.turnEnd, ResetAt: reset}})
			if tc.turnEnd == adapter.Limited {
				if v.Worker.State != "limited" || v.Worker.ResumesAtUS == nil || *v.Worker.ResumesAtUS != reset.UnixMicro() ||
					value(v.Worker.Model) != "new" || value(v.Worker.Effort) != "high" {
					t.Fatalf("second limit = %+v", v.Worker)
				}
				return
			}
			if v.Worker.State != "running" || value(v.Worker.SubState) != "idle" {
				t.Fatalf("after resume note = %s/%s", v.Worker.State, value(v.Worker.SubState))
			}
			mustEvent(t, a, mail)
			if !reflect.DeepEqual(app.landings, []string{limitResumeNote, "held mail"}) {
				t.Fatalf("landings = %v", app.landings)
			}
		})
	}
}

func TestChangeModelAtLimitStartsWithStoredPair(t *testing.T) {
	a, store, app, clock, _ := limitModelFixture(t, false, settings.LimitResumeNever)
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
	change := cmd("change", "change_model")
	change.Args = []byte(`{"model":"new","effort":"high"}`)
	v := mustEvent(t, a, ActorEvent{Command: &change})
	assertLimitModelOutcome(t, store, change.ID, "done", "")
	if app.catalogReads != 1 || len(app.settings) != 0 || app.modelReads != 0 || len(app.launches) != 1 {
		t.Fatalf("catalog reads = %d, writes = %v, read-backs = %d, launches = %d",
			app.catalogReads, app.settings, app.modelReads, len(app.launches))
	}
	launch := app.launches[0]
	nonce := value(v.Worker.LaunchNonce)
	if launch.Model != "new" || value(launch.Effort) != "high" || nonce == "" ||
		v.Worker.ResumesAtUS == nil || *v.Worker.ResumesAtUS != clock.Now().UnixMicro() || len(app.landings) != 0 {
		t.Fatalf("launch pair = %q/%q, nonce = %q, resume deadline = %v, landings = %v",
			launch.Model, value(launch.Effort), nonce, v.Worker.ResumesAtUS, app.landings)
	}
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("try", "start"))})
	assertLimitModelOutcome(t, store, "try", "refused", "The worker is already starting.")
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: nonce, RoomJoined: true, Reachable: true}})
	if !reflect.DeepEqual(app.landings, []string{limitResumeNote}) || len(app.launches) != 1 {
		t.Fatalf("landings = %v, launches = %d", app.landings, len(app.launches))
	}
}

func TestChangeModelAtLimitPreservesWaitOnFailureOrSamePair(t *testing.T) {
	for _, tc := range []struct {
		name, args, outcome, text string
		catalogReads, modelReads  int
		writes                    []string
	}{
		{"unconfirmed", `{"model":"new","effort":"high"}`, "failed", "The app didn't confirm the change.", 1, 1, []string{"new", "old"}},
		{"invalid", `{"model":"new","effort":"low"}`, "refused", "Choose an effort level for this model.", 1, 0, nil},
		{"same pair", `{"model":"old","effort":null}`, "done", "", 0, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, store, app, _, before := limitModelFixture(t, true, settings.LimitResumeAlways)
			change := cmd("change", "change_model")
			change.Args = []byte(tc.args)
			v := mustEvent(t, a, ActorEvent{Command: &change})
			assertLimitModelOutcome(t, store, change.ID, tc.outcome, tc.text)
			if v.Worker.State != "limited" || value(v.Worker.Model) != "old" || v.Worker.Effort != nil ||
				!reflect.DeepEqual(v.Worker.ResumesAtUS, before.Worker.ResumesAtUS) ||
				app.catalogReads != tc.catalogReads || app.modelReads != tc.modelReads ||
				!reflect.DeepEqual(app.settings, tc.writes) || len(app.landings) != 0 || len(app.launches) != 0 {
				t.Fatalf("worker = %+v, writes = %v, reads = %d/%d, landings = %v, launches = %d",
					v.Worker, app.settings, app.catalogReads, app.modelReads, app.landings, len(app.launches))
			}
		})
	}
}

func TestChangeModelAtLimitClaudeNotIdlePreservesWait(t *testing.T) {
	a, store, app, _, before := limitModelFixture(t, false, settings.LimitResumeAlways)
	setCalls := 0
	app.onSetModel = func(context.Context) error {
		setCalls++
		if setCalls == 1 {
			return claude.ErrNotIdle
		}
		return nil
	}

	change := cmd("change", "change_model")
	change.Args = []byte(`{"model":"new","effort":"high"}`)
	view := mustEvent(t, a, ActorEvent{Command: &change})
	assertLimitModelOutcome(t, store, change.ID, "failed", "The app didn't confirm the change.")

	saved, err := store.loadWorker(context.Background(), change.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.State != "limited" || value(saved.Model) != value(before.Worker.Model) ||
		!equalEffort(saved.Effort, before.Worker.Effort) || !reflect.DeepEqual(saved.ResumesAtUS, before.Worker.ResumesAtUS) ||
		value(saved.LaunchNonce) != value(before.Worker.LaunchNonce) || view.OperationID != "" {
		t.Fatalf("failed switch changed the limited worker: before = %+v, saved = %+v, operation = %q",
			before.Worker, saved, view.OperationID)
	}
	if setCalls != 1 || app.modelReads != 0 || len(app.landings) != 0 || len(app.launches) != 0 {
		t.Fatalf("set attempts = %d, read-backs = %d, landings = %v, launches = %d",
			setCalls, app.modelReads, app.landings, len(app.launches))
	}
}

func TestChangeModelAtLimitRecoversJournalWithProcessDown(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "unconfirmed"
		if committed {
			name = "committed"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store, _ := openActorStore(t)
			worker := runningLimitWorker()
			now := time.Now()
			reset := now.Add(time.Minute).UnixMicro()
			worker.State, worker.SubState, worker.ResumesAtUS = "limited", nil, &reset
			worker.Model = stringPtr("old")
			command := cmd("change", "change_model")
			op := operationRecord{
				MemberID: command.MemberID, CommandID: command.ID, Kind: command.Kind, Phase: "forward",
				Args:     json.RawMessage(`{"model":"new","effort":"high"}`),
				Snapshot: json.RawMessage(`{"model":"old","effort":null}`),
				Commit:   roomCommit{State: "none"}, StartedAtUS: now.UnixMicro(),
				Steps: []journalStep{{Step: "snapshot", Status: "done"}, {Step: "set_model", Status: "done"}, {Step: "read_back", Status: "pending"}},
			}
			if committed {
				op.Steps[2].Status = "done"
				op.Commit.State = "committed"
				worker.Model, worker.Effort = stringPtr("new"), stringPtr("high")
			}
			if err := store.save(ctx, &worker, &op); err != nil {
				t.Fatal(err)
			}
			app := &limitModelApp{}
			a, err := NewActor(ctx, store, worker.MemberID, app, &actorRoom{}, ActorOptions{AppName: "Claude Code"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(a.Close)
			view := mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "off"}})
			if view.OperationID != "" || len(app.landings) != 0 || len(app.settings) != 0 || app.modelReads != 0 {
				t.Fatalf("journal = %q, landings = %v, writes = %v, read-backs = %d",
					view.OperationID, app.landings, app.settings, app.modelReads)
			}
			if !committed {
				assertLimitModelOutcome(t, store, command.ID, "failed", errHostRestarted.Error())
				if view.Worker.State != "limited" || view.Worker.LaunchNonce != nil ||
					!reflect.DeepEqual(view.Worker.ResumesAtUS, &reset) ||
					value(view.Worker.Model) != "old" || len(app.launches) != 0 {
					t.Fatalf("interrupted worker = %+v, launches = %d", view.Worker, len(app.launches))
				}
				return
			}
			assertLimitModelOutcome(t, store, command.ID, "done", "")
			if len(app.launches) != 1 || app.launches[0].Model != "new" || value(app.launches[0].Effort) != "high" {
				t.Fatalf("launches = %+v", app.launches)
			}
		})
	}
}

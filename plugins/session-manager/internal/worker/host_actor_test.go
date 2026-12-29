package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type actorApp struct {
	adapter.Adapter
	mu                       sync.Mutex
	stops, compacts, creates int
	err                      error
	class                    adapter.Class
	blockStop                func()
}

func (a *actorApp) ID() string { return "claude-stream-json" }
func (a *actorApp) Capabilities(context.Context) (adapter.Capabilities, error) {
	return adapter.Capabilities{ChangeModel: true, Compact: true, AbortTurn: true, RemoveOptions: []string{"keep", "delete"}}, nil
}
func (a *actorApp) Stop(context.Context, adapter.Subject) error {
	if a.blockStop != nil {
		a.blockStop()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stops++
	return a.err
}
func (a *actorApp) Compact(context.Context, adapter.Subject) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.compacts++
	return a.err
}
func (a *actorApp) AbortTurn(context.Context, adapter.Subject) error { return a.err }
func (a *actorApp) Create(context.Context, string, map[string]json.RawMessage, string, adapter.Effort) (adapter.Subject, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.creates++
	return adapter.Subject{Namespace: "claude", Value: "new"}, a.err
}
func (a *actorApp) Adopt(context.Context, string) (adapter.Subject, string, error) {
	return adapter.Subject{Namespace: "claude", Value: "existing"}, ".", a.err
}
func (a *actorApp) DeleteSession(context.Context, adapter.Subject) error { return a.err }
func (a *actorApp) ArchiveSession(context.Context, adapter.Subject) error {
	return adapter.ErrUnsupported
}
func (a *actorApp) ReadModel(context.Context, adapter.Subject) (string, *string, error) {
	return "model", nil, a.err
}
func (a *actorApp) Classify(error) adapter.Class { return a.class }

type actorRoom struct {
	activities []*string
	rawBodies  []string
	mu         sync.Mutex
	reports    []teamup.WorkerReport
	results    map[string]teamup.WorkerCommandResult
	resultErr  error
	reportErr  error
	rebinds    int
	rebound    map[string]bool
}

func (r *actorRoom) PutWorkerReport(_ context.Context, _ string, raw json.RawMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var report teamup.WorkerReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return err
	}
	r.reports = append(r.reports, report)
	r.rawBodies = append(r.rawBodies, string(raw))
	if report.Rebind != nil {
		if r.rebound == nil {
			r.rebound = map[string]bool{}
		}
		if !r.rebound[report.Rebind.CommandID] {
			r.rebound[report.Rebind.CommandID] = true
			r.rebinds++
		}
	}
	return r.reportErr
}
func (r *actorRoom) PostCommandResult(_ context.Context, id string, result teamup.WorkerCommandResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.results == nil {
		r.results = map[string]teamup.WorkerCommandResult{}
	}
	r.results[id] = result
	return r.resultErr
}
func actorFixture(t *testing.T, w WorkerRecord) (*Actor, *HostStore, *actorApp, *actorRoom) {
	t.Helper()
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	app := &actorApp{}
	room := &actorRoom{}
	a, err := NewActor(context.Background(), s, w.MemberID, app, room, ActorOptions{Now: func() time.Time { return time.Unix(10, 0) }, Wait: func(context.Context, time.Duration) error { return nil }, AppName: "Claude Code", CapabilityRefusal: func(string) string { return "" }, StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a, s, app, room
}
func cmd(id, kind string) teamup.HostCommand {
	return teamup.HostCommand{ID: id, MemberID: "member", Kind: kind, Args: json.RawMessage(`{}`)}
}
func mustEvent(t *testing.T, a *Actor, e ActorEvent) ActorView {
	t.Helper()
	v, err := a.Handle(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func TestActorAdmissionUsesStateAtQueueHeadAndDurableDuplicate(t *testing.T) {
	w := sampleWorker()
	w.RunSwitch = "run"
	w.State = "running"
	idle := "idle"
	w.SubState = &idle
	a, s, app, room := actorFixture(t, w)
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))})
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("compact", "compact"))})
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))})
	app.mu.Lock()
	stops, compacts := app.stops, app.compacts
	app.mu.Unlock()
	if stops != 1 || compacts != 0 {
		t.Fatalf("stops %d compacts %d", stops, compacts)
	}
	room.mu.Lock()
	result := room.results["compact"]
	room.mu.Unlock()
	if result.Outcome != "refused" || result.Text != "The worker isn't running. Start it first." {
		t.Fatal(result)
	}
	if _, err := s.loadOutcome(context.Background(), "stop"); err != nil {
		t.Fatal("ACK deleted replay authority", err)
	}
}
func ptrCommand(c teamup.HostCommand) *teamup.HostCommand { return &c }
func TestActorReportFailureRetriesOnlyAtHeartbeat(t *testing.T) {
	a, _, _, room := actorFixture(t, sampleWorker())
	room.mu.Lock()
	room.reportErr = errors.New("offline")
	room.mu.Unlock()
	mustEvent(t, a, ActorEvent{Connected: true})
	room.mu.Lock()
	n := len(room.reports)
	room.reportErr = nil
	room.mu.Unlock()
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	room.mu.Lock()
	if len(room.reports) != n {
		t.Fatal("invented retry loop")
	}
	room.mu.Unlock()
	mustEvent(t, a, ActorEvent{Heartbeat: true})
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.reports) != n+1 {
		t.Fatal("heartbeat did not retry")
	}
}

// Independent state model for app-event sequences. It does not call the
// production admission or transition helpers.
func TestActorStateReferenceModel(t *testing.T) {
	for seed := int64(0); seed < 8; seed++ {
		t.Run(time.Unix(seed, 0).String(), func(t *testing.T) {
			w := sampleWorker()
			w.RunSwitch = "run"
			w.State = "running"
			idle := "idle"
			w.SubState = &idle
			a, _, app, room := actorFixture(t, w)
			rng := rand.New(rand.NewSource(seed))
			state, sub := "running", "idle"
			for i := 0; i < 100; i++ {
				kind := []adapter.EventKind{adapter.Idle, adapter.Busy, adapter.Error, adapter.Exited, adapter.Limited}[rng.Intn(5)]
				class := adapter.Class(rng.Intn(5))
				app.class = class
				wantChange := false
				if kind == adapter.Limited {
					if state == "running" {
						state, sub, wantChange = "limited", "", true
					}
				} else if state == "limited" {
					if kind == adapter.Error && class != adapter.Recoverable {
						state, sub, wantChange = "needs_you", "", true
					}
				} else if kind == adapter.Idle || kind == adapter.Busy {
					if state == "running" || (state == "recovering" && kind == adapter.Busy) {
						next := map[adapter.EventKind]string{adapter.Idle: "idle", adapter.Busy: "busy"}[kind]
						wantChange = state != "running" || next != sub
						state, sub = "running", next
					}
				} else if state != "stopped" && state != "needs_you" {
					next := "recovering"
					if class != adapter.Recoverable {
						next = "needs_you"
					}
					wantChange = state != next || sub != ""
					state, sub = next, ""
				}
				room.mu.Lock()
				before := len(room.reports)
				room.mu.Unlock()
				v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: kind, Err: errors.New("native")}})
				if v.Worker.State != state || value(v.Worker.SubState) != sub {
					t.Fatalf("seed=%d i=%d got=%+v want=%s/%s", seed, i, v.Worker, state, sub)
				}
				room.mu.Lock()
				after := len(room.reports)
				room.mu.Unlock()
				if wantChange && after != before+1 {
					t.Fatalf("state change missing report %d -> %d", before, after)
				}
			}
		})
	}
}

func TestActorCreateQueuesThenAdmitsAgainstCompletedState(t *testing.T) {
	a, s, app, room := actorFixture(t, sampleWorker())
	view := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("create", "create"))})
	if view.OperationID != "create" {
		t.Fatal(view)
	}
	op, err := s.loadOperation(context.Background(), "member")
	if err != nil {
		t.Fatal(err)
	}
	if op.Commit.State != "none" {
		t.Fatal("precommit rebind committed Create")
	}
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "old", RoomJoined: true, Reachable: true}})
	if _, err := s.loadOutcome(context.Background(), "stop"); err == nil {
		t.Fatal("queued stop executed before join")
	}
	view = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	if view.OperationID != "" || view.Worker.State != "stopped" {
		t.Fatal(view)
	}
	app.mu.Lock()
	creates, stops := app.creates, app.stops
	app.mu.Unlock()
	room.mu.Lock()
	defer room.mu.Unlock()
	if creates != 1 || stops != 1 || room.rebinds != 1 || room.results["create"].Outcome != "done" || room.results["stop"].Outcome != "done" {
		t.Fatal(creates, stops, room.results)
	}
}

func TestActorUndoAttemptsAndUnknownCreateAcrossRestart(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.RunSwitch = "run"
	w.State = "starting"
	op := operationRecord{MemberID: w.MemberID, CommandID: "create", Kind: "create", Args: []byte(`{}`), Phase: "forward", Steps: []journalStep{{Step: "reserve", Status: "done"}, {Step: "create_conversation", Status: "pending"}}, Snapshot: []byte(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
	if err := s.save(ctx, &w, &op); err != nil {
		t.Fatal(err)
	}
	app := &actorApp{}
	room := &actorRoom{}
	a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code", Wait: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	mustEvent(t, a, ActorEvent{Connected: true})
	app.mu.Lock()
	creates := app.creates
	app.mu.Unlock()
	if creates != 0 {
		t.Fatal("repeated unknown Create")
	}
	room.mu.Lock()
	result := room.results["create"]
	room.mu.Unlock()
	if result.Outcome != "failed" || result.Text != "The host restarted during this command." {
		t.Fatal(result)
	}
	if _, err := s.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("reserve was not undone", err)
	}
	if len(result.Result) != 0 && string(result.Result) != "null" {
		t.Fatal("Claude Create left an undo effect", string(result.Result))
	}
}

func TestActorClearLostRebindReplaysAndCommitsOnce(t *testing.T) {
	ctx := context.Background()
	a, s, _, room := actorFixture(t, sampleWorker())
	// Give Clear a real running old subject without mutating actor-owned state.
	a.Close()
	w := sampleWorker()
	w.RunSwitch = "run"
	w.State = "running"
	w.SubState = stringPtr("idle")
	w.SubjectNamespace = stringPtr("claude")
	w.SubjectValue = stringPtr("old")
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	app := &actorApp{}
	room.reportErr = errors.New("answer lost")
	options := ActorOptions{AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }, Wait: func(context.Context, time.Duration) error { return nil }}
	a, err := NewActor(ctx, s, w.MemberID, app, room, options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Handle(ctx, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))}); err == nil {
		t.Fatal("wanted lost answer")
	}
	op, err := s.loadOperation(ctx, "member")
	if err != nil || op.Commit.State != "in_flight" {
		t.Fatal(op, err)
	}
	raw := op.Steps[len(op.Steps)-1].Request.Body
	a.Close()
	room.mu.Lock()
	room.reportErr = nil
	room.mu.Unlock()
	a, err = NewActor(ctx, s, w.MemberID, app, room, options)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	view := mustEvent(t, a, ActorEvent{Connected: true})
	if view.OperationID != "clear" {
		t.Fatal(view)
	}
	view = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	if view.OperationID != "" || view.Worker.State != "running" || value(view.Worker.SubjectValue) != "new" {
		t.Fatal(view)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.rebinds != 1 || room.results["clear"].Outcome != "done" {
		t.Fatal(room.rebinds, room.results)
	}
	var replayBodies []string
	for i, report := range room.reports {
		if report.Rebind != nil {
			replayBodies = append(replayBodies, room.rawBodies[i])
		}
	}
	if len(replayBodies) != 2 || replayBodies[0] != raw || replayBodies[1] != raw {
		t.Fatalf("actor replay changed bytes: %q", replayBodies)
	}
	var original teamup.WorkerReport
	if err := json.Unmarshal([]byte(raw), &original); err != nil {
		t.Fatal(err)
	}
	if original.Rebind == nil || original.Rebind.Subject.Value != "new" {
		t.Fatal(original)
	}
}

func TestActorWorkersDoNotLockEachOtherDuringNativeStep(t *testing.T) {
	w := sampleWorker()
	w.State = "running"
	w.SubState = stringPtr("idle")
	w.RunSwitch = "run"
	a, shared, app, _ := actorFixture(t, w)
	started, release := make(chan struct{}), make(chan struct{})
	app.blockStop = func() { close(started); <-release }
	finished := make(chan error, 1)
	go func() {
		_, err := a.Handle(context.Background(), ActorEvent{Command: ptrCommand(cmd("one", "stop"))})
		finished <- err
	}()
	<-started
	other := cloneWorker(w)
	other.MemberID = "other"
	if err := shared.save(context.Background(), &other, nil); err != nil {
		t.Fatal(err)
	}
	b, err := NewActor(context.Background(), shared, other.MemberID, &actorApp{}, &actorRoom{}, ActorOptions{AppName: "Claude Code"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	second := cmd("two", "stop")
	second.MemberID = "other"
	_, err = b.Handle(ctx, ActorEvent{Command: &second})
	close(release)
	if err != nil {
		t.Fatal("independent worker serialized behind native call", err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestActorClearCrashMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, condition string
		committed       bool
	}{
		{"before send", `NEW.commit_state='in_flight'`, false},
		{"after 204 before committed write", `NEW.commit_state='committed'`, true},
		{"after committed write", `NEW.commit_state='committed' AND json_extract(NEW.steps_json,'$[#-1].step')='start_app'`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, path := openActorStore(t)
			w := sampleWorker()
			w.State = "running"
			w.SubState = stringPtr("idle")
			w.RunSwitch = "run"
			w.SubjectNamespace = stringPtr("claude")
			w.SubjectValue = stringPtr("old")
			if err := s.save(ctx, &w, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`CREATE TRIGGER crash_step BEFORE UPDATE ON operation WHEN ` + tc.condition + ` BEGIN SELECT RAISE(ABORT,'crash'); END`); err != nil {
				t.Fatal(err)
			}
			app := &actorApp{}
			room := &actorRoom{}
			options := ActorOptions{AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }, Wait: func(context.Context, time.Duration) error { return nil }}
			a, err := NewActor(ctx, s, w.MemberID, app, room, options)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.Handle(ctx, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))}); err == nil {
				t.Fatal("crash point not reached")
			}
			a.Close()
			if _, err := s.db.Exec(`DROP TRIGGER crash_step`); err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			s, err = OpenHostStore(ctx, path, "room", "host")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			a, err = NewActor(ctx, s, w.MemberID, app, room, options)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			mustEvent(t, a, ActorEvent{Connected: true})
			if tc.committed {
				mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
			}
			room.mu.Lock()
			defer room.mu.Unlock()
			result := room.results["clear"]
			if tc.committed {
				if result.Outcome != "done" || room.rebinds != 1 {
					t.Fatal(result, room.rebinds)
				}
			} else if result.Outcome != "failed" || room.rebinds != 0 {
				t.Fatal(result, room.rebinds)
			}
		})
	}
}

func TestActorRemoveFailureRetainsCleanupThenUpgradesSameResult(t *testing.T) {
	a, s, app, room := actorFixture(t, sampleWorker())
	app.err = errors.New("can't close app")
	c := cmd("remove", "remove")
	c.Args = []byte(`{"conversation":"keep"}`)
	v := mustEvent(t, a, ActorEvent{Command: &c})
	if v.Worker.State != "removed" || v.OperationID != "remove" {
		t.Fatal(v)
	}
	op, err := s.loadOperation(context.Background(), "member")
	if err != nil || op.Kind != "remove" {
		t.Fatal(op, err)
	}
	room.mu.Lock()
	failed := room.results["remove"]
	room.mu.Unlock()
	if failed.Outcome != "failed" {
		t.Fatal(failed)
	}
	app.err = nil
	mustEvent(t, a, ActorEvent{Command: &c}) // duplicates replay; they do not retry cleanup.
	app.mu.Lock()
	stops := app.stops
	app.mu.Unlock()
	if stops != 1 {
		t.Fatal("duplicate retried cleanup", stops)
	}
	mustEvent(t, a, ActorEvent{Connected: true})
	room.mu.Lock()
	result := room.results["remove"]
	room.mu.Unlock()
	if result.Outcome != "done" || string(result.Result) != `{"type":"remove","conversation":"kept"}` {
		t.Fatal(result)
	}
	if _, err := s.loadWorker(context.Background(), "member"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("worker retained", err)
	}
	if _, err := s.loadOperation(context.Background(), "member"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("cleanup operation retained", err)
	}
}

func TestActorCommandReferenceModel(t *testing.T) {
	for seed := int64(0); seed < 12; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			app := &resumeTestApp{actorApp: &actorApp{}}
			room := &actorRoom{}
			tick := int64(100)
			options := ActorOptions{Now: func() time.Time { return time.Unix(tick, 0) }, Wait: func(context.Context, time.Duration) error { return nil }, AppName: "Claude Code", CapabilityRefusal: func(string) string { return "" }, StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }, ModelStep: func(_ context.Context, _ string, _ WorkerRecord, args json.RawMessage) (string, *string, error) {
				var pair struct {
					Model  string  `json:"model"`
					Effort *string `json:"effort"`
				}
				err := json.Unmarshal(args, &pair)
				return pair.Model, pair.Effort, err
			}}
			w := sampleWorker()
			a, err := NewReservedActor(ctx, s, w, app, room, options)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			initial := "create"
			if seed%2 == 1 {
				initial = "add_existing"
			}
			c := cmd("initial", initial)
			c.Args = []byte(`{"conversation":"existing"}`)
			mustEvent(t, a, ActorEvent{Command: &c})
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
			state, sub, reason := "running", "idle", adapter.Recoverable
			const requestedModel = "new-model"
			model := ""
			modelPending := false
			resumeNotes := 0
			rng := rand.New(rand.NewSource(seed))
			kinds := []string{"start", "stop", "clear", "compact", "change_model", "stop_task"}
			for i := 0; i < 150; i++ {
				tick++
				if rng.Intn(4) == 0 {
					kind := []adapter.EventKind{adapter.Idle, adapter.Busy, adapter.Error, adapter.Exited, adapter.Limited}[rng.Intn(5)]
					app.class = adapter.Class(rng.Intn(5))
					event := adapter.Event{Kind: kind, Err: errors.New("native")}
					if state != "stopped" && state != "needs_you" {
						if kind == adapter.Limited {
							if state == "running" {
								state, sub = "limited", ""
							}
						} else if state == "limited" {
							if kind == adapter.Error && app.class != adapter.Recoverable {
								state, sub, reason = "needs_you", "", app.class
							}
						} else if kind == adapter.Busy && (state == "running" || state == "recovering") {
							state, sub = "running", "busy"
						} else if kind == adapter.Idle && state == "running" {
							sub = "idle"
						} else if kind == adapter.Error || kind == adapter.Exited {
							state, sub, reason = "recovering", "", app.class
							if reason != adapter.Recoverable {
								state = "needs_you"
							}
						}
					}
					if state != "running" {
						modelPending = false
					} else if kind == adapter.Idle && modelPending {
						model, modelPending = requestedModel, false
					}
					v := mustEvent(t, a, ActorEvent{App: &event})
					if v.Worker.State != state || value(v.Worker.SubState) != sub || value(v.Worker.Model) != model {
						t.Fatalf("event seed=%d i=%d got=%+v want=%s/%s model=%q", seed, i, v.Worker, state, sub, model)
					}
					continue
				}
				kind := kinds[rng.Intn(len(kinds))]
				allowed := false
				switch kind {
				case "start":
					allowed = state == "stopped" || state == "needs_you" || state == "limited"
				case "stop":
					allowed = state != "stopped"
				case "clear":
					allowed = (state == "running" && sub == "idle") || (state == "needs_you" && reason == adapter.ConversationUnavailable)
				case "compact":
					allowed = state == "running" && sub == "idle"
				case "change_model":
					allowed = state == "running" || state == "stopped" || state == "needs_you" || state == "limited"
				case "stop_task":
					allowed = state == "running" && sub == "busy"
				}
				c := cmd(fmt.Sprintf("command-%d", i), kind)
				heldChange := false
				resumeWithNewModel := false
				if kind == "change_model" {
					c.Args = []byte(`{"model":"` + requestedModel + `","effort":null}`)
					heldChange = state == "running" && sub == "busy" && model != requestedModel
					resumeWithNewModel = state == "limited" && model != requestedModel
					modelPending = heldChange
					if allowed && !heldChange {
						model = requestedModel
					}
				}
				mustEvent(t, a, ActorEvent{Command: &c})
				if allowed {
					switch kind {
					case "start", "clear":
						modelPending = false
						limited := state == "limited"
						state, sub = "running", "idle"
						if limited {
							sub = "busy"
							resumeNotes++
						}
						mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
					case "stop":
						state, sub = "stopped", ""
						modelPending = false
					case "change_model":
						if resumeWithNewModel {
							state, sub = "running", "busy"
							resumeNotes++
							mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
						}
					}
				}
				v := mustEvent(t, a, ActorEvent{})
				room.mu.Lock()
				result := room.results[c.ID]
				reportCount := len(room.reports)
				room.mu.Unlock()
				want := "refused"
				if allowed {
					want = "done"
				}
				// NEXTMODEL's held command has no outcome until a later event.
				if heldChange {
					want = ""
				}
				if result.Outcome != want || v.OperationID != "" || v.Worker.State != state ||
					value(v.Worker.SubState) != sub || value(v.Worker.Model) != model {
					t.Fatalf("command seed=%d i=%d kind=%s got=%+v/%+v want=%s/%s/%s model=%q", seed, i, kind, result, v, want, state, sub, model)
				}
				app.mu.Lock()
				noteCount := len(app.notes)
				before := []int{app.stops, app.creates, app.compacts, noteCount}
				app.mu.Unlock()
				if noteCount != resumeNotes {
					t.Fatalf("command seed=%d i=%d kind=%s landed %d resume notes, want %d", seed, i, kind, noteCount, resumeNotes)
				}
				mustEvent(t, a, ActorEvent{Command: &c})
				app.mu.Lock()
				after := []int{app.stops, app.creates, app.compacts, len(app.notes)}
				app.mu.Unlock()
				if !reflect.DeepEqual(before, after) {
					t.Fatal("duplicate repeated native effect", kind)
				}
				room.mu.Lock()
				if len(room.reports) != reportCount {
					t.Fatal("duplicate repeated state change", kind)
				}
				room.mu.Unlock()
				if state == "stopped" {
					v = mustEvent(t, a, ActorEvent{RecoveryTick: true})
					if v.Worker.State != "stopped" {
						t.Fatal("stopped auto-started")
					}
				}
			}
			c = cmd("remove", "remove")
			c.Args = []byte(`{"conversation":"keep"}`)
			v := mustEvent(t, a, ActorEvent{Command: &c})
			if v.Worker.State != "removed" {
				t.Fatal(v)
			}
		})
	}
}

func TestActorUndoRetriesAreDurableAndReverseOrdered(t *testing.T) {
	ctx := context.Background()
	s, path := openActorStore(t)
	w := sampleWorker()
	w.Adapter = "codex-app-server"
	w.State = "starting"
	w.RunSwitch = "run"
	w.SubjectNamespace = stringPtr("claude")
	w.SubjectValue = stringPtr("new")
	text := "join failed"
	op := operationRecord{MemberID: w.MemberID, CommandID: "create", Kind: "create", Args: []byte(`{}`), Phase: "undo", FailureText: &text, Steps: []journalStep{{Step: "reserve", Status: "done"}, {Step: "create_conversation", Status: "done"}, {Step: "start_app", Status: "done", Attempts: 1}}, Snapshot: []byte(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
	if err := s.save(ctx, &w, &op); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	var err error
	s, err = OpenHostStore(ctx, path, "room", "host")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	app := &undoActorApp{actorApp: actorApp{}, failure: errors.New("native failure")}
	room := &actorRoom{}
	var waits []time.Duration
	a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code", Wait: func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	mustEvent(t, a, ActorEvent{Connected: true})
	if !reflect.DeepEqual(app.calls, []string{"stop", "stop", "delete", "delete", "delete"}) {
		t.Fatal("not reverse or unbounded retry", app.calls)
	}
	if len(waits) < 5 || !reflect.DeepEqual(waits[:5], []time.Duration{2 * time.Second, 4 * time.Second, time.Second, 2 * time.Second, 4 * time.Second}) {
		t.Fatal(waits)
	}
	room.mu.Lock()
	result := room.results["create"]
	room.mu.Unlock()
	if result.Outcome != "failed" || !strings.Contains(result.Text, "Couldn't undo: stopping the app (Claude Code returned an error).") || !strings.Contains(result.Text, "Couldn't undo: removing the new conversation (Claude Code returned an error).") {
		t.Fatal(result)
	}
	var undo struct {
		NotUndone []notUndoneStep `json:"not_undone"`
	}
	if err := json.Unmarshal(result.Result, &undo); err != nil {
		t.Fatal(err)
	}
	if len(undo.NotUndone) != 2 {
		t.Fatal(undo)
	}
	for _, s := range undo.NotUndone {
		if s.Reason != "app_error" || s.Detail != "native failure" {
			t.Fatal(s)
		}
	}
}

func (*undoActorApp) ID() string { return "codex-app-server" }

type undoActorApp struct {
	actorApp
	failure error
	calls   []string
}

func (a *undoActorApp) Stop(context.Context, adapter.Subject) error {
	a.calls = append(a.calls, "stop")
	return a.failure
}
func (a *undoActorApp) DeleteSession(context.Context, adapter.Subject) error {
	a.calls = append(a.calls, "delete")
	return a.failure
}

func TestActorCrashAfterLastUndoAttemptDoesNotInventSuccess(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.Adapter = "codex-app-server"
	text := "original failure"
	op := operationRecord{MemberID: w.MemberID, CommandID: "create", Kind: "create", Args: []byte(`{}`), Phase: "undo", FailureText: &text, Steps: []journalStep{{Step: "reserve", Status: "done"}, {Step: "create_conversation", Status: "done", Attempts: 3}}, Snapshot: []byte(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
	if err := s.save(ctx, &w, &op); err != nil {
		t.Fatal(err)
	}
	room := &actorRoom{}
	app := &undoActorApp{}
	a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code", Wait: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	mustEvent(t, a, ActorEvent{Connected: true})
	if len(app.calls) != 0 {
		t.Fatal("exceeded persisted retry bound")
	}
	room.mu.Lock()
	result := room.results["create"]
	room.mu.Unlock()
	if result.Outcome != "failed" || !strings.Contains(string(result.Result), `"reason":"app_error"`) {
		t.Fatal("unconfirmed last attempt invented success", result)
	}
}

// Crash every durable mark of the admitted single-step operations. This is
// separate from the random reference model so the boundary oracle is explicit:
// a committed switch/native return finishes; a still-pending native effect is
// never repeated merely to get a success result.
func TestActorSingleOperationCrashMarks(t *testing.T) {
	for _, kind := range []string{"start", "stop", "compact", "stop_task"} {
		for _, mark := range []string{"pending", "done"} {
			t.Run(kind+"/"+mark, func(t *testing.T) {
				ctx := context.Background()
				s, path := openActorStore(t)
				w := sampleWorker()
				w.Model = stringPtr("old")
				w.SubjectNamespace = stringPtr("claude")
				w.SubjectValue = stringPtr("old")
				if kind != "start" {
					w.State = "running"
					w.SubState = stringPtr("idle")
					w.RunSwitch = "run"
				}
				if kind == "stop_task" {
					w.SubState = stringPtr("busy")
				}
				if err := s.save(ctx, &w, nil); err != nil {
					t.Fatal(err)
				}
				nativeStep := map[string]string{"start": "set_switch", "stop": "set_switch", "compact": "compact", "stop_task": "abort"}[kind]
				// Failing the next mark simulates a crash after the chosen durable mark.
				trigger := `NEW.kind='` + kind + `' AND json_extract(NEW.steps_json,'$[#-1].step')='` + nativeStep + `' AND json_extract(NEW.steps_json,'$[#-1].status')='done'`
				if mark == "done" {
					if kind == "start" {
						trigger = `NEW.kind='start' AND json_extract(NEW.steps_json,'$[#-1].step')='start_app'`
					} else if kind == "stop" {
						trigger = `NEW.kind='stop' AND json_extract(NEW.steps_json,'$[#-1].step')='stop_app'`
					} else {
						trigger = "0"
					}
				}
				if _, err := s.db.Exec(`CREATE TRIGGER crash_step BEFORE UPDATE ON operation WHEN ` + trigger + ` BEGIN SELECT RAISE(ABORT,'crash'); END`); err != nil {
					t.Fatal(err)
				}
				app := &actorApp{}
				room := &actorRoom{}
				options := ActorOptions{AppName: "Claude Code", CapabilityRefusal: func(string) string { return "" }, StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }, Wait: func(context.Context, time.Duration) error { return nil }}
				a, err := NewActor(ctx, s, w.MemberID, app, room, options)
				if err != nil {
					t.Fatal(err)
				}
				_, callErr := a.Handle(ctx, ActorEvent{Command: ptrCommand(cmd("operation", kind))})
				if mark == "pending" || kind == "start" || kind == "stop" {
					if callErr == nil {
						t.Fatal("crash point not reached")
					}
				}
				a.Close()
				if _, err := s.db.Exec(`DROP TRIGGER crash_step`); err != nil {
					t.Fatal(err)
				}
				_ = s.Close()
				s, err = OpenHostStore(ctx, path, "room", "host")
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				a, err = NewActor(ctx, s, w.MemberID, app, room, options)
				if err != nil {
					t.Fatal(err)
				}
				defer a.Close()
				mustEvent(t, a, ActorEvent{Connected: true})
				if kind == "start" && mark == "done" {
					mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
				}
				room.mu.Lock()
				result := room.results["operation"]
				room.mu.Unlock()
				want := "failed"
				if mark == "done" {
					want = "done"
				}
				if result.Outcome != want {
					t.Fatal(result, want)
				}
				app.mu.Lock()
				compacts := app.compacts
				app.mu.Unlock()
				if kind == "compact" && compacts != 1 {
					t.Fatal("Compact was repeated after crash", compacts)
				}
			})
		}
	}
}

func TestCreateRunningReportsOnlyAtOperationCommit(t *testing.T) {
	for _, kind := range []string{"create", "add_existing"} {
		t.Run(kind, func(t *testing.T) {
			a, s, _, room := actorFixture(t, sampleWorker())
			c := cmd(kind, kind)
			c.Args = json.RawMessage(`{"conversation":"existing"}`)
			mustEvent(t, a, ActorEvent{Command: &c})
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
			mustEvent(t, a, ActorEvent{Context: &teamup.WorkerContext{}})
			mustEvent(t, a, ActorEvent{Connected: true})
			op, err := s.loadOperation(context.Background(), "member")
			if err != nil || op.Commit.State != "none" {
				t.Fatal(op, err)
			}
			room.mu.Lock()
			before := append([]teamup.WorkerReport(nil), room.reports...)
			room.mu.Unlock()
			for _, r := range before {
				if r.State == "running" {
					t.Fatalf("running PUT before report_running: %+v", r)
				}
			}
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
			room.mu.Lock()
			defer room.mu.Unlock()
			running := 0
			for _, r := range room.reports {
				if r.State == "running" {
					running++
				}
			}
			if running != 1 || room.results[kind].Outcome != "done" {
				t.Fatal("expected only the operation's commit PUT", running, room.results)
			}
		})
	}
}

func TestInflightDuplicateIsDroppedBeforeQueueAdmission(t *testing.T) {
	a, s, app, room := actorFixture(t, sampleWorker())
	c := cmd("create", "create")
	mustEvent(t, a, ActorEvent{Command: &c})
	// await_join keeps the operation active while the same ID is re-dispatched.
	mustEvent(t, a, ActorEvent{Command: &c})
	// Drain every event before inspecting the actor-owned queue.
	a.inboxMu.Lock()
	pending := len(a.inbox)
	a.inboxMu.Unlock()
	if pending != 0 || len(a.queue) != 0 {
		t.Fatalf("duplicate was admitted to queue: pending=%d queue=%v", pending, a.queue)
	}
	op, err := s.loadOperation(context.Background(), "member")
	if err != nil || op.CommandID != c.ID {
		t.Fatal(op, err)
	}
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	app.mu.Lock()
	creates := app.creates
	app.mu.Unlock()
	room.mu.Lock()
	defer room.mu.Unlock()
	if creates != 1 || room.rebinds != 1 || len(room.results) != 1 || room.results[c.ID].Outcome != "done" {
		t.Fatal(creates, room.rebinds, room.results)
	}
}

func (*actorApp) Static() adapter.Capabilities {
	return adapter.Capabilities{ChangeModel: true, Compact: true, AbortTurn: true, RemoveOptions: []string{"keep", "delete"}}
}
func (*actorApp) Candidates(context.Context) ([]adapter.Candidate, error) {
	return []adapter.Candidate{}, nil
}

func TestAddExistingUserActionFailureRollsBackAcrossRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			ctx := context.Background()
			s, path := openActorStore(t)
			w := sampleWorker()
			room := &actorRoom{}
			app := &actorApp{}
			text := "This conversation is open in another Codex window. Close it there, then add it again."
			opts := ActorOptions{AppName: "Codex", StartApp: func(context.Context, WorkerRecord) (string, error) {
				return "", fmt.Errorf("wrapped: %w", &adapter.UserActionError{Text: text, Err: errors.New("already has an active writer")})
			}}
			if restart {
				if _, err := s.db.Exec(`CREATE TRIGGER crash_undo BEFORE UPDATE ON operation WHEN OLD.phase = 'undo' BEGIN SELECT RAISE(ABORT,'crash'); END`); err != nil {
					t.Fatal(err)
				}
			}
			a, err := NewReservedActor(ctx, s, w, app, room, opts)
			if err != nil {
				t.Fatal(err)
			}
			c := cmd("add-open", "add_existing")
			c.Args = []byte(`{"conversation":"existing"}`)
			_, err = a.Handle(ctx, ActorEvent{Command: &c})
			if restart {
				if err == nil {
					t.Fatal("restart point not reached")
				}
				op, e := s.loadOperation(ctx, w.MemberID)
				if e != nil || op.Phase != "undo" || value(op.FailureText) != text {
					t.Fatalf("journal: %+v %v", op, e)
				}
				a.Close()
				if _, e = s.db.Exec(`DROP TRIGGER crash_undo`); e != nil {
					t.Fatal(e)
				}
				if e = s.Close(); e != nil {
					t.Fatal(e)
				}
				s, e = OpenHostStore(ctx, path, "room", "host")
				if e != nil {
					t.Fatal(e)
				}
				defer s.Close()
				a, e = NewActor(ctx, s, w.MemberID, app, room, opts)
				if e != nil {
					t.Fatal(e)
				}
				mustEvent(t, a, ActorEvent{Connected: true})
			} else if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			o, e := s.loadOutcome(ctx, c.ID)
			if e != nil || o.Outcome != "failed" || o.Text != text {
				t.Fatalf("outcome: %+v %v", o, e)
			}
			if _, e = s.loadWorker(ctx, w.MemberID); !errors.Is(e, sql.ErrNoRows) {
				t.Fatal("worker retained", e)
			}
			if _, e = s.loadOperation(ctx, w.MemberID); !errors.Is(e, sql.ErrNoRows) {
				t.Fatal("operation retained", e)
			}
		})
	}
}

func (*actorApp) History(context.Context, adapter.Subject, string, adapter.HistoryQuery) (adapter.HistoryPage, error) {
	return adapter.HistoryPage{}, adapter.ErrUnsupported
}

func (r *actorRoom) PutWorkerActivity(_ context.Context, _ string, text *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if text != nil {
		v := *text
		text = &v
	}
	r.activities = append(r.activities, text)
	return nil
}

func (*actorApp) Commands(context.Context, adapter.Subject) ([]adapter.AppCommand, error) {
	return nil, nil
}
func (*actorApp) Send(context.Context, adapter.Subject, string) (adapter.SendResult, error) {
	return adapter.Sent(), nil
}

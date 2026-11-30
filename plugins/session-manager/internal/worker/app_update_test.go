package worker

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

type appUpdateTestAdapter struct {
	actorApp
	models          []adapter.ModelChoice
	capsErr         error
	capabilityReads int
	version         string
	versionReads    int
	modelWrites     int
}

func (app *appUpdateTestAdapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	app.capabilityReads++
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 15*time.Second {
		return adapter.Capabilities{}, errors.New("capabilities read has no 15-second deadline")
	}
	return adapter.Capabilities{Models: app.models}, app.capsErr
}

func (app *appUpdateTestAdapter) AppVersion(context.Context) string {
	app.versionReads++
	return app.version
}

func (app *appUpdateTestAdapter) SetModel(context.Context, adapter.Subject, string, adapter.Effort) error {
	app.modelWrites++
	return nil
}

func appUpdateActor(t *testing.T, w WorkerRecord, app *appUpdateTestAdapter, start func(WorkerRecord) error) (*Actor, *HostStore, *actorClock, *[]string) {
	t.Helper()
	ctx := context.Background()
	store, _ := openActorStore(t)
	if err := store.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	clock := &actorClock{now: time.Unix(10, 0)}
	var logs []string
	a, err := NewActor(ctx, store, w.MemberID, app, &actorRoom{}, ActorOptions{
		Now:             clock.Now,
		Timer:           func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} },
		RecoveryWarning: func() time.Duration { return 5 * time.Second },
		AppName:         "Claude Code", Log: func(line string) { logs = append(logs, line) },
		StartApp: func(_ context.Context, w WorkerRecord) (string, error) { return "nonce", start(w) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, store, clock, &logs
}

func TestAppUpdateMissingModelStopsRecovery(t *testing.T) {
	w := sampleWorker()
	w.Model = stringPtr("old")
	app := &appUpdateTestAdapter{models: []adapter.ModelChoice{{Model: "new"}}}
	attempts := 0
	a, _, _, _ := appUpdateActor(t, w, app, func(WorkerRecord) error {
		attempts++
		return errors.New("raw launch failure")
	})
	got := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))}).Worker
	const reason = "Claude Code no longer offers the model old. Change the model, then press Start."
	if got.State != "needs_you" || value(got.Reason) != reason || got.LaunchNonce != nil || app.capabilityReads != 1 {
		t.Fatalf("state=%s reason=%q launch=%v capability reads=%d", got.State, value(got.Reason), got.LaunchNonce, app.capabilityReads)
	}
	mustEvent(t, a, ActorEvent{RecoveryTick: true})
	if attempts != 1 {
		t.Fatalf("start attempts=%d, want 1", attempts)
	}
}

func TestAppUpdateInconclusiveModelCheckKeepsRecovery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		models []adapter.ModelChoice
		err    error
	}{
		{name: "read failed", err: errors.New("could not read")},
		{name: "empty list"},
		{name: "model still present even if effort changed", models: []adapter.ModelChoice{{Model: "old", Efforts: []string{"new"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := sampleWorker()
			w.Model, w.Effort = stringPtr("old"), stringPtr("previous")
			app := &appUpdateTestAdapter{models: tc.models, capsErr: tc.err}
			a, _, clock, _ := appUpdateActor(t, w, app, func(WorkerRecord) error { return errors.New("raw launch failure") })
			mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))})
			clock.advance(5*time.Second + time.Nanosecond)
			got := mustEvent(t, a, ActorEvent{}).Worker
			if got.State != "recovering" || value(got.Reason) != "Can't reach Claude Code. Still trying." || app.capabilityReads != 1 {
				t.Fatalf("state=%s reason=%q capability reads=%d", got.State, value(got.Reason), app.capabilityReads)
			}
		})
	}
}

func TestAppUpdateVersionRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, newVersion, warning, state, reason string
		finalClass                               adapter.Class
	}{
		{"changed", "1.1", "Claude Code was updated from 1.0 to 1.1. Teamup can't start it yet. Still trying.", "needs_you", "Claude Code was updated from 1.0 to 1.1, and Teamup can't start it since. Update Teamup, or go back to 1.0. The details are in the host's log.", adapter.Recoverable},
		{"changed when the next failure is native", "1.1", "Claude Code was updated from 1.0 to 1.1. Teamup can't start it yet. Still trying.", "needs_you", "Claude Code was updated from 1.0 to 1.1, and Teamup can't start it since. Update Teamup, or go back to 1.0. The details are in the host's log.", adapter.AuthRequired},
		{"unchanged", "1.0", "Can't reach Claude Code. Still trying.", "recovering", "Can't reach Claude Code. Still trying.", adapter.Recoverable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &appUpdateTestAdapter{version: "1.0"}
			var startErr error
			a, store, clock, _ := appUpdateActor(t, sampleWorker(), app, func(WorkerRecord) error { return startErr })
			mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))})
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
			startErr = errors.New("app launch failed")
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
			mustEvent(t, a, ActorEvent{RecoveryTick: true})
			clock.advance(5 * time.Second)
			if reason := value(mustEvent(t, a, ActorEvent{}).Worker.Reason); reason != "" {
				t.Fatalf("warning at threshold: %q", reason)
			}
			app.version = tc.newVersion
			clock.advance(time.Nanosecond)
			got := mustEvent(t, a, ActorEvent{}).Worker
			if got.State != "recovering" || value(got.Reason) != tc.warning {
				t.Errorf("warning state=%s reason=%q, want recovering with %q", got.State, value(got.Reason), tc.warning)
			}
			app.class = tc.finalClass
			for range 2 {
				got = mustEvent(t, a, ActorEvent{RecoveryTick: true}).Worker
				if got.State != tc.state || value(got.Reason) != tc.reason {
					t.Errorf("after retry: state=%s reason=%q, want %s with %q", got.State, value(got.Reason), tc.state, tc.reason)
				}
			}
			var stored string
			if err := store.db.QueryRow("SELECT app_version FROM workers WHERE member_id='member'").Scan(&stored); err != nil || stored != "1.0" {
				t.Errorf("stored version=%q, err=%v", stored, err)
			}
			if app.versionReads != 3 {
				t.Errorf("version reads=%d, want one on success and two in recovery", app.versionReads)
			}
		})
	}
}

func TestAppUpdateChangeModelWhileStopped(t *testing.T) {
	for _, tc := range []struct {
		state, model, outcome, text string
	}{
		{"stopped", "new", "done", ""},
		{"needs_you", "new", "done", ""},
		{"needs_you", "missing", "refused", "Claude Code doesn't offer the model missing. Choose one of the models it lists."},
		{"recovering", "new", "refused", "The worker is reconnecting. Try again when it's running."},
	} {
		t.Run(tc.state+"/"+tc.model, func(t *testing.T) {
			w := sampleWorker()
			w.State, w.Model = tc.state, stringPtr("old")
			if tc.state != "stopped" {
				w.RunSwitch = "run"
			}
			if tc.state == "needs_you" {
				w.Reason = stringPtr("Claude Code no longer offers the model old. Change the model, then press Start.")
			}
			if tc.state == "recovering" {
				w.RecoveringSinceUS = int64ptr(time.Unix(10, 0).UnixMicro())
			}
			app := &appUpdateTestAdapter{models: []adapter.ModelChoice{{Model: "new", Efforts: []string{"high"}}}}
			var launched WorkerRecord
			a, store, _, _ := appUpdateActor(t, w, app, func(w WorkerRecord) error { launched = w; return nil })
			command := cmd("change", "change_model")
			command.Args = []byte(`{"model":"` + tc.model + `","effort":"high"}`)
			got := mustEvent(t, a, ActorEvent{Command: &command}).Worker
			o, err := store.loadOutcome(context.Background(), command.ID)
			if err != nil || o.Outcome != tc.outcome || o.Text != tc.text {
				t.Fatalf("outcome=%+v, err=%v", o, err)
			}
			if got.State != tc.state || got.RunSwitch != w.RunSwitch || value(got.Reason) != value(w.Reason) || app.modelWrites != 0 || launched.MemberID != "" {
				t.Fatalf("change moved the worker or ran native work: state=%s, writes=%d, launch=%+v", got.State, app.modelWrites, launched)
			}
			wantModel, wantEffort := "old", ""
			if tc.outcome == "done" {
				wantModel, wantEffort = tc.model, "high"
			}
			saved, err := store.loadWorker(context.Background(), w.MemberID)
			if err != nil || value(saved.Model) != wantModel || value(saved.Effort) != wantEffort {
				t.Fatalf("saved pair=%q/%q, err=%v", value(saved.Model), value(saved.Effort), err)
			}
			if tc.outcome == "done" {
				mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))})
				if value(launched.Model) != wantModel || value(launched.Effort) != wantEffort {
					t.Fatalf("next start pair=%q/%q", value(launched.Model), value(launched.Effort))
				}
			}
		})
	}
}

func TestAppUpdateLogsDistinctStartFailures(t *testing.T) {
	cause := errors.New("one")
	a, _, clock, logs := appUpdateActor(t, sampleWorker(), &appUpdateTestAdapter{}, func(WorkerRecord) error { return cause })
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))})
	for range 2 {
		mustEvent(t, a, ActorEvent{RecoveryTick: true})
	}
	cause = errors.New("two")
	mustEvent(t, a, ActorEvent{RecoveryTick: true})
	want := []string{"worker member: start failed: recoverable: one", "worker member: start failed: recoverable: two"}
	if !slices.Equal(*logs, want) {
		t.Errorf("logs=%q, want %q", *logs, want)
	}
	clock.advance(10 * time.Minute)
	mustEvent(t, a, ActorEvent{RecoveryTick: true})
	if !slices.Equal(*logs, append(want, want[1])) {
		t.Errorf("logs after 10 minutes=%q", *logs)
	}
}

// The predecessor schema (version 3, with app_version) is refused unchanged:
// the owner's stores are converted by hand at the install (AT-345).
func TestHostStoreRefusesVersion3Unchanged(t *testing.T) {
	ddl, err := os.ReadFile("testdata/host-store-v3.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "v3.sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl) + `;
		INSERT INTO meta VALUES(1,3,'room','host',1);
		INSERT INTO workers(member_id,adapter,folder,template_id,template_json,run_switch,state,created_at_us,updated_at_us)
		VALUES('member','claude-stream-json','/project','template','{}','stopped','stopped',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	store, err := OpenHostStore(context.Background(), path, "room", "host")
	if store != nil {
		store.Close()
	}
	if err == nil || err.Error() != "The worker store is from an older Teamup. Run the release upgrade first. ("+path+")" {
		t.Fatalf("v3 store: %v", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("refused store was modified")
	}
}

func TestHostStoreAdmitsAnAntigravityWorker(t *testing.T) {
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.Adapter, w.SubjectNamespace, w.SubjectValue = "antigravity-acp", stringPtr("antigravity"), stringPtr("7feb2913-9f4c-49f3-a328-1a8f1dc67fbd")
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.loadWorker(context.Background(), w.MemberID)
	if err != nil || got.Adapter != "antigravity-acp" {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	w.MemberID, w.SubjectValue, w.Adapter = "other", stringPtr("x"), "not-an-app"
	if err := s.save(context.Background(), &w, nil); err == nil {
		t.Fatal("unknown adapter admitted")
	}
}

func TestAppUpdateKeepsRetryingAfterShortSuccessfulRecovery(t *testing.T) {
	app := &appUpdateTestAdapter{version: "1.0"}
	var startErr error
	a, _, clock, _ := appUpdateActor(t, sampleWorker(), app, func(WorkerRecord) error { return startErr })
	joined := ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}}
	exited := ActorEvent{App: &adapter.Event{Kind: adapter.Exited}}
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))})
	mustEvent(t, a, joined)
	mustEvent(t, a, exited)
	clock.advance(time.Second)
	mustEvent(t, a, ActorEvent{RecoveryTick: true})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	got := mustEvent(t, a, joined).Worker
	if got.State != "running" || value(got.SubState) != "busy" || app.versionReads != 2 {
		t.Fatalf("recovery join after a native Busy: %s/%s, version reads=%d", got.State, value(got.SubState), app.versionReads)
	}

	clock.advance(time.Second)
	mustEvent(t, a, exited)
	app.version = "1.1"
	startErr = errors.New("app start failed after direct recovery join")
	mustEvent(t, a, ActorEvent{RecoveryTick: true})
	clock.advance(3*time.Second + time.Nanosecond)
	const want = "Claude Code was updated from 1.0 to 1.1. Teamup can't start it yet. Still trying."
	for range 2 {
		got = mustEvent(t, a, ActorEvent{RecoveryTick: true}).Worker
		if got.State != "recovering" || value(got.Reason) != want {
			t.Fatalf("state=%s reason=%q, want recovering with %q", got.State, value(got.Reason), want)
		}
	}
}

func TestAppUpdateLimitedLaunchChecksStoredModel(t *testing.T) {
	for _, tc := range []struct {
		name        string
		afterLaunch bool
		models      []adapter.ModelChoice
		wantState   string
	}{
		{"Try now with missing model", false, []adapter.ModelChoice{{Model: "new"}}, "needs_you"},
		{"pre-join error with missing model", true, []adapter.ModelChoice{{Model: "new"}}, "needs_you"},
		{"Try now with empty catalog", false, nil, "limited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := sampleWorker()
			w.RunSwitch, w.State = "run", "limited"
			w.ResumesAtUS = int64ptr(time.Unix(10, 0).UnixMicro())
			w.Model = stringPtr("old")
			app := &appUpdateTestAdapter{models: tc.models}
			cause := errors.New("raw start failure")
			a, store, _, logs := appUpdateActor(t, w, app, func(WorkerRecord) error {
				if tc.afterLaunch {
					return nil
				}
				return cause
			})
			mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("try-now", "start"))})
			if tc.afterLaunch {
				mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: cause}})
			}
			got := mustEvent(t, a, ActorEvent{}).Worker
			if got.State != tc.wantState || got.LaunchNonce != nil || app.capabilityReads != 1 {
				t.Fatalf("state=%s nonce=%v capability reads=%d, want %s and one read", got.State, got.LaunchNonce, app.capabilityReads, tc.wantState)
			}
			if tc.wantState == "needs_you" {
				const reason = "Claude Code no longer offers the model old. Change the model, then press Start."
				if value(got.Reason) != reason || got.ResumesAtUS != nil || !slices.Equal(*logs, []string{"worker member: start failed: model_unavailable: raw start failure"}) {
					t.Fatalf("reason=%q deadline=%v logs=%q", value(got.Reason), got.ResumesAtUS, *logs)
				}
			} else if got.ResumesAtUS == nil {
				t.Fatal("limited worker lost its retry deadline")
			}
			outcome, err := store.loadOutcome(context.Background(), "try-now")
			if err != nil || outcome.Outcome != "done" {
				t.Fatalf("Try now outcome=%+v: %v", outcome, err)
			}
		})
	}
}

func TestAppUpdateReopenedRecoveryKeepsTimestampUntilJoin(t *testing.T) {
	w := sampleWorker()
	w.RunSwitch, w.State = "run", "recovering"
	w.RecoveringSinceUS = int64ptr(time.Unix(6, 0).UnixMicro())
	w.AppVersion = stringPtr("1.0")
	app := &appUpdateTestAdapter{version: "1.0"}
	var startErr error
	a, store, clock, logs := appUpdateActor(t, w, app, func(WorkerRecord) error { return startErr })
	startup := ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "last_state"}}
	got := mustEvent(t, a, startup).Worker
	if got.State != "recovering" || got.LaunchNonce == nil || got.RecoveringSinceUS == nil || *got.RecoveringSinceUS != *w.RecoveringSinceUS {
		t.Fatalf("retry awaiting join: state=%s nonce=%v recovering_since=%v", got.State, got.LaunchNonce, got.RecoveringSinceUS)
	}

	a.Close()
	startErr = errors.New("repeated startup error")
	reopen := func() *Actor {
		t.Helper()
		reopened, err := NewActor(context.Background(), store, w.MemberID, app, &actorRoom{}, a.options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reopened.Close)
		return reopened
	}
	first := reopen()
	got = mustEvent(t, first, startup).Worker
	if got.State != "recovering" || got.RecoveringSinceUS == nil || *got.RecoveringSinceUS != *w.RecoveringSinceUS || app.versionReads != 1 || len(*logs) != 1 {
		t.Fatalf("first failure after reopen: state=%s recovering_since=%v reads=%d logs=%q", got.State, got.RecoveringSinceUS, app.versionReads, *logs)
	}
	first.Close()
	clock.advance(2 * time.Second)
	second := reopen()
	got = mustEvent(t, second, startup).Worker
	if got.State != "recovering" || got.RecoveringSinceUS == nil || *got.RecoveringSinceUS != *w.RecoveringSinceUS || value(got.Reason) != "Can't reach Claude Code. Still trying." {
		t.Fatalf("second reopen: state=%s reason=%q recovering_since=%v", got.State, value(got.Reason), got.RecoveringSinceUS)
	}
	if app.versionReads != 3 || len(*logs) != 2 || (*logs)[0] != (*logs)[1] {
		t.Fatalf("reopen should read again and reset log deduplication: reads=%d logs=%q", app.versionReads, *logs)
	}
}

func TestAppUpdateLogsLimitedLaunchFailureWhenStopAlsoFails(t *testing.T) {
	w := sampleWorker()
	w.RunSwitch, w.State = "run", "limited"
	w.ResumesAtUS = int64ptr(time.Unix(10, 0).UnixMicro())
	w.Model = stringPtr("old")
	stopErr := errors.New("native shutdown failed")
	startErr := errors.New("native launch failed before joining")
	app := &appUpdateTestAdapter{models: []adapter.ModelChoice{{Model: "old"}}}
	app.actorApp.err = stopErr
	a, _, _, logs := appUpdateActor(t, w, app, func(WorkerRecord) error { return nil })

	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("try-now", "start"))})
	if got := mustEvent(t, a, ActorEvent{}).Worker; got.State != "limited" || got.LaunchNonce == nil {
		t.Fatalf("Try now did not launch and wait for a join: state=%s nonce=%v", got.State, got.LaunchNonce)
	}
	for range 2 {
		_, err := a.Handle(context.Background(), ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: startErr}})
		if !errors.Is(err, stopErr) {
			t.Fatalf("app event returned %v, want %v", err, stopErr)
		}
	}
	want := []string{"worker member: start failed: recoverable: native launch failed before joining"}
	if !slices.Equal(*logs, want) {
		t.Errorf("host log after start and stop both failed: got=%q want=%q", *logs, want)
	}
}

// AT-403: the read that words a failed start asks for the worker's model, so
// an app that can wait for the model's provider to appear does so.
type modelAwareAppUpdateAdapter struct {
	*appUpdateTestAdapter
	asked  []string
	answer []adapter.ModelChoice
}

func (app *modelAwareAppUpdateAdapter) CapabilitiesForModel(_ context.Context, model string) (adapter.Capabilities, error) {
	app.asked = append(app.asked, model)
	return adapter.Capabilities{Models: app.answer}, nil
}

func TestAppUpdateWordingReadAsksForTheWorkersModel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		answer    []adapter.ModelChoice
		wantNeeds bool
	}{
		{"the model is in the answer", []adapter.ModelChoice{{Model: "old"}, {Model: "new"}}, false},
		{"the model is still missing", []adapter.ModelChoice{{Model: "new"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := sampleWorker()
			w.Model = stringPtr("old")
			base := &appUpdateTestAdapter{models: []adapter.ModelChoice{{Model: "new"}}}
			app := &modelAwareAppUpdateAdapter{appUpdateTestAdapter: base, answer: tc.answer}
			a, _, _, _ := appUpdateActor(t, w, base, func(WorkerRecord) error { return errors.New("raw launch failure") })
			a.app = app
			got := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))}).Worker
			if base.capabilityReads != 0 || len(app.asked) != 1 || app.asked[0] != "old" {
				t.Fatalf("plain reads %d, asked %v", base.capabilityReads, app.asked)
			}
			if (got.State == "needs_you") != tc.wantNeeds {
				t.Fatalf("state %s reason %q", got.State, value(got.Reason))
			}
		})
	}
}

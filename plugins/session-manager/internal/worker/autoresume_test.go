package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestLimitedCommandTable(t *testing.T) {
	for _, tc := range []struct{ kind, text string }{
		{"start", ""}, {"stop", ""}, {"remove", ""}, {"change_autocompact", ""},
		{"clear", "The worker is waiting for its usage limit to reset. Press Try now, or stop it first."},
		{"compact", "The worker is waiting for its usage limit to reset. Press Try now, or stop it first."},
		{"change_model", "The worker is waiting for its usage limit to reset. Press Try now, or stop it first."},
		{"stop_task", "The worker has no task running."},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			got, err := commandRefusal("limited", "", "", tc.kind)
			if err != nil || got != tc.text {
				t.Fatalf("got %q %v; want %q", got, err, tc.text)
			}
		})
	}
}

type resumeTestApp struct {
	*actorApp
	appID  string
	notes  []string
	ids    []string
	starts int
}

func (a *resumeTestApp) ID() string {
	if a.appID != "" {
		return a.appID
	}
	return a.actorApp.ID()
}
func (a *resumeTestApp) Land(_ context.Context, id, prompt string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.notes = append(a.notes, prompt)
	a.ids = append(a.ids, id)
	return nil
}
func autoresumeActor(t *testing.T, w WorkerRecord, configure ...func(*ActorOptions)) (*Actor, *HostStore, *resumeTestApp, *actorRoom, *actorClock) {
	t.Helper()
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	app := &resumeTestApp{actorApp: &actorApp{}, appID: w.Adapter}
	room := &actorRoom{}
	clock := &actorClock{now: time.Unix(10, 0)}
	options := ActorOptions{Now: clock.Now, Timer: clock.Timer, AppName: "Claude Code", LimitRetryInterval: func() time.Duration { return time.Minute }, StartApp: func(context.Context, WorkerRecord) (string, error) {
		app.mu.Lock()
		app.starts++
		app.mu.Unlock()
		return "new-nonce", nil
	}}
	for _, f := range configure {
		f(&options)
	}
	a, err := NewActor(context.Background(), s, w.MemberID, app, room, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, s, app, room, clock
}
func runningLimitWorker() WorkerRecord {
	w := sampleWorker()
	w.State = "running"
	w.RunSwitch = "run"
	w.SubState = stringPtr("busy")
	w.LaunchNonce = stringPtr("nonce")
	return w
}
func TestLimitResumeArithmetic(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, tc := range []struct {
		reset time.Time
		want  time.Duration
	}{{time.Time{}, time.Minute}, {now.Add(-time.Second), time.Minute}, {now, time.Minute}, {now.Add(20 * time.Second), 20 * time.Second}, {now.Add(time.Hour), time.Minute}} {
		if got := limitResumeAt(now, tc.reset, time.Minute).Sub(now); got != tc.want {
			t.Fatalf("%v: %v want %v", tc.reset, got, tc.want)
		}
	}
}
func TestLimitKeepsProcessDropsUntakenAndResumesWithHostNote(t *testing.T) {
	a, s, app, _, clock := autoresumeActor(t, runningLimitWorker())
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	// Simulate an accepted landing which has not yet been taken.
	a.queued = map[string]bool{"mail": true}
	var settled []string
	a.options.Landed = func(id string, started bool, reason string) { settled = append(settled, id) }
	v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited, ResetAt: clock.Now().Add(30 * time.Second)}})
	if v.Worker.State != "limited" || v.Worker.SubState != nil || value(v.Worker.LaunchNonce) != "nonce" || *v.Worker.ResumesAtUS != clock.Now().Add(30*time.Second).UnixMicro() {
		t.Fatal(v)
	}
	if len(settled) != 1 || settled[0] != "mail" {
		t.Fatal(settled)
	}
	if _, err := a.Handle(context.Background(), ActorEvent{Landing: &Landing{Nonce: "nonce", RequestID: "late", Prompt: "mail"}}); err == nil {
		t.Fatal("mail landed while limited")
	}
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("try", "start"))})
	v = mustEvent(t, a, ActorEvent{})
	if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" || v.Worker.ResumesAtUS != nil {
		t.Fatal(v)
	}
	app.mu.Lock()
	notes := append([]string(nil), app.notes...)
	ids := append([]string(nil), app.ids...)
	starts := app.starts
	app.mu.Unlock()
	if len(notes) != 1 || notes[0] != limitResumeNote || starts != 0 {
		t.Fatalf("notes=%v starts=%d", notes, starts)
	}
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Taken, RequestID: ids[0]}})
	if len(settled) != 1 {
		t.Fatal("host note settled room mail")
	}
	o, err := s.loadOutcome(context.Background(), "try")
	if err != nil || o.Outcome != "done" {
		t.Fatal(o, err)
	}
	clock.advance(time.Hour)
	mustEvent(t, a, ActorEvent{})
	app.mu.Lock()
	defer app.mu.Unlock()
	if len(app.notes) != 1 {
		t.Fatal("stale timer landed another note")
	}
}
func TestLimitedProcessEventsAndRestartAlarm(t *testing.T) {
	for _, kind := range []adapter.EventKind{adapter.Exited, adapter.Error} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			a, _, app, _, clock := autoresumeActor(t, runningLimitWorker())
			v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
			at := *v.Worker.ResumesAtUS
			v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: kind, Err: errors.New("gone")}})
			if v.Worker.State != "limited" || v.Worker.LaunchNonce != nil || *v.Worker.ResumesAtUS != at {
				t.Fatal(v)
			}
			app.mu.Lock()
			stops := app.stops
			app.mu.Unlock()
			if (kind == adapter.Error) != (stops == 1) {
				t.Fatal("wrong process stop", stops)
			}
			// A fresh host startup must preserve the exact deadline, even policy off.
			v = mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "off"}})
			if v.Worker.State != "limited" || *v.Worker.ResumesAtUS != at || v.Worker.LaunchNonce != nil {
				t.Fatal(v)
			}
			clock.advance(time.Minute)
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				v = mustEvent(t, a, ActorEvent{})
				if v.Worker.LaunchNonce != nil {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if value(v.Worker.LaunchNonce) != "new-nonce" || v.Worker.State != "limited" {
				t.Fatal(v)
			}
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "new-nonce", RoomJoined: true, Reachable: true}})
			app.mu.Lock()
			defer app.mu.Unlock()
			if len(app.notes) != 1 || app.notes[0] != limitResumeNote {
				t.Fatal(app.notes)
			}
		})
	}
}
func TestLimitedNeedsYouAndStopClearDeadline(t *testing.T) {
	for _, action := range []string{"stop", "needs_you", "link_lost"} {
		t.Run(action, func(t *testing.T) {
			a, _, app, _, _ := autoresumeActor(t, runningLimitWorker())
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
			var v ActorView
			switch action {
			case "stop":
				v = mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))})
				if v.Worker.State != "stopped" || v.Worker.ResumesAtUS != nil {
					t.Fatal(v)
				}
			case "needs_you":
				app.class = adapter.AuthRequired
				v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: errors.New("auth")}})
				if v.Worker.State != "needs_you" || v.Worker.ResumesAtUS != nil || v.Worker.LaunchNonce != nil {
					t.Fatal(v)
				}
			case "link_lost":
				v = mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: "nonce"}})
				if v.Worker.State != "limited" || v.Worker.LaunchNonce != nil {
					t.Fatal(v)
				}
			}
		})
	}
}
func TestLimitWindowsReplaceAndAgeAtReport(t *testing.T) {
	a, _, _, room, clock := autoresumeActor(t, runningLimitWorker())
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limits, Windows: []adapter.LimitWindow{{BucketID: "claude", Slot: "five_hour", Kind: "five_hour", WindowMinutes: 300, UsedPercent: 6, ObservedAt: clock.Now(), Source: "claude.stream"}}}})
	// Read via actor output, rather than racing the running actor's observation.
	mustEvent(t, a, ActorEvent{Connected: true})
	clock.advance(16 * time.Minute)
	mustEvent(t, a, ActorEvent{Connected: true})
	room.mu.Lock()
	last := room.reports[len(room.reports)-1]
	room.mu.Unlock()
	if len(last.Limits) != 1 || !last.Limits[0].Historical || last.Limits[0].UsedPercent != 6 {
		t.Fatal(last)
	}
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limits, Windows: []adapter.LimitWindow{}}})
	room.mu.Lock()
	last = room.reports[len(room.reports)-1]
	room.mu.Unlock()
	if last.Limits == nil || len(last.Limits) != 0 {
		t.Fatal(last)
	}
}

func TestAccountFreeResumesOnlySameAdapterOnHost(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprint(queued), func(t *testing.T) {
			a, _, appA, _, _ := autoresumeActor(t, runningLimitWorker())
			wb := runningLimitWorker()
			wb.MemberID = "member-b"
			b, _, _, _, _ := autoresumeActor(t, wb)
			wc := runningLimitWorker()
			wc.MemberID = "member-c"
			wc.Adapter = "codex-app-server"
			c, _, appC, _, _ := autoresumeActor(t, wc)
			h := &Host{actors: map[string]*Actor{"member": a, "member-b": b, "member-c": c}}
			h.registerAccountResume(context.Background(), b, "member-b", wb.Adapter)
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
			mustEvent(t, c, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
			if queued {
				mustEvent(t, b, ActorEvent{Landing: &Landing{Nonce: "nonce", RequestID: "queued", Prompt: "queued mail"}})
			}
			mustEvent(t, b, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
			if queued {
				v := mustEvent(t, b, ActorEvent{})
				if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" {
					t.Fatal("queued source must stay busy", v)
				}
			}
			v := mustEvent(t, a, ActorEvent{})
			if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" {
				t.Fatal(v)
			}
			v = mustEvent(t, c, ActorEvent{})
			if v.Worker.State != "limited" {
				t.Fatal(v)
			}
			appA.mu.Lock()
			n := len(appA.notes)
			appA.mu.Unlock()
			appC.mu.Lock()
			nc := len(appC.notes)
			appC.mu.Unlock()
			if n != 1 || nc != 0 {
				t.Fatalf("notes same=%d other=%d", n, nc)
			}

		})
	}
}

func TestHostStoreLimitedDeadlineConstraintAndPersistence(t *testing.T) {
	s, _ := openActorStore(t)
	w := runningLimitWorker()
	w.State = "limited"
	w.SubState = nil
	at := int64(123456789)
	w.ResumesAtUS = &at
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.loadWorker(context.Background(), w.MemberID)
	if err != nil || got.ResumesAtUS == nil || *got.ResumesAtUS != at {
		t.Fatal(got, err)
	}
	if _, err := s.db.Exec(`UPDATE workers SET resumes_at_us=NULL`); err == nil {
		t.Fatal("limited without deadline was stored")
	}
	if _, err := s.db.Exec(`UPDATE workers SET state='stopped'`); err == nil {
		t.Fatal("nonlimited with deadline was stored")
	}
}

// A failed start is a recovery failure, not another usage-limit wait.
func TestLimitResumeFailuresBackoffThenLandOneNote(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprint(manual), func(t *testing.T) {
			attempts := 0
			a, s, app, _, clock := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
				o.RecoveryWarning = func() time.Duration { return 2 * time.Second }
				o.StartApp = func(context.Context, WorkerRecord) (string, error) {
					attempts++
					if attempts <= 3 {
						return "", errors.New("offline")
					}
					return "new-nonce", nil
				}
			})
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
			event := ActorEvent{LimitResume: true}
			if manual {
				event = ActorEvent{Command: ptrCommand(cmd("try-retry", "start"))}
			}
			v := mustEvent(t, a, event)
			if manual {
				v = mustEvent(t, a, ActorEvent{})
			}
			for i, delay := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
				if attempts != i+1 || v.Worker.State != "limited" || v.Worker.LaunchNonce != nil || v.Worker.ResumesAtUS == nil || *v.Worker.ResumesAtUS != clock.Now().Add(delay).UnixMicro() {
					t.Fatalf("attempt %d: count=%d view=%+v", i, attempts, v.Worker)
				}
				stored, err := s.loadWorker(context.Background(), v.Worker.MemberID)
				if err != nil || *stored.ResumesAtUS != *v.Worker.ResumesAtUS {
					t.Fatal(stored, err)
				}
				clock.advance(delay)
				deadline := time.Now().Add(time.Second)
				for time.Now().Before(deadline) {
					v = mustEvent(t, a, ActorEvent{})
					if (i < 2 && v.Worker.ResumesAtUS != nil && *v.Worker.ResumesAtUS > clock.Now().UnixMicro()) || (i == 2 && v.Worker.LaunchNonce != nil) {
						break
					}
					time.Sleep(time.Millisecond)
				}
			}
			if attempts != 4 || v.Worker.State != "limited" || value(v.Worker.LaunchNonce) != "new-nonce" || value(v.Worker.Reason) != "Can't reach Claude Code. Still trying." {
				t.Fatal(attempts, v.Worker)
			}
			v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "new-nonce", RoomJoined: true, Reachable: true}})
			if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" || v.Worker.ResumesAtUS != nil || v.Worker.Reason != nil {
				t.Fatal(v.Worker)
			}
			app.mu.Lock()
			notes := append([]string(nil), app.notes...)
			app.mu.Unlock()
			if len(notes) != 1 || notes[0] != limitResumeNote {
				t.Fatal(notes)
			}
			if manual {
				o, err := s.loadOutcome(context.Background(), "try-retry")
				if err != nil || o.Outcome != "done" {
					t.Fatal(o, err)
				}
			}
		})
	}
}

func TestLimitResumeJoinFailuresRemainLimited(t *testing.T) {
	for _, kind := range []string{"exit", "link", "error", "timeout"} {
		t.Run(kind, func(t *testing.T) {
			a, _, _, _, clock := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) { o.JoinTimeout = func() time.Duration { return time.Second } })
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
			v := mustEvent(t, a, ActorEvent{LimitResume: true})
			if value(v.Worker.LaunchNonce) != "new-nonce" {
				t.Fatal(v.Worker)
			}
			switch kind {
			case "exit":
				v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
			case "error":
				v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: errors.New("offline")}})
			case "link":
				v = mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: "new-nonce"}})
			case "timeout":
				clock.advance(time.Second)
				deadline := time.Now().Add(time.Second)
				for time.Now().Before(deadline) {
					v = mustEvent(t, a, ActorEvent{})
					if v.Worker.LaunchNonce == nil {
						break
					}
					time.Sleep(time.Millisecond)
				}
			}
			if v.Worker.State != "limited" || v.Worker.LaunchNonce != nil || v.Worker.ResumesAtUS == nil || *v.Worker.ResumesAtUS != clock.Now().Add(time.Second).UnixMicro() {
				t.Fatal(v.Worker)
			}
		})
	}
}

func TestLimitedRestoreDerivesAlarmDespiteRestartPolicy(t *testing.T) {
	for _, overdue := range []bool{false, true} {
		t.Run(fmt.Sprint(overdue), func(t *testing.T) {
			w := runningLimitWorker()
			w.State, w.SubState = "limited", nil
			at := time.Unix(40, 0).UnixMicro()
			if overdue {
				at = time.Unix(5, 0).UnixMicro()
			}
			w.ResumesAtUS = &at
			a, _, app, _, clock := autoresumeActor(t, w)
			v := mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "off"}})
			if v.Worker.State != "limited" || v.Worker.LaunchNonce != nil || *v.Worker.ResumesAtUS != at {
				t.Fatal(v.Worker)
			}
			if overdue {
				clock.advance(0)
			} else {
				clock.advance(30 * time.Second)
			}
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				v = mustEvent(t, a, ActorEvent{})
				if v.Worker.LaunchNonce != nil {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if value(v.Worker.LaunchNonce) != "new-nonce" {
				t.Fatal(v.Worker)
			}
			// Startup may arrive after an overdue alarm, too. It must not stop that resume.
			v = mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "off"}})
			if v.Worker.State != "limited" || value(v.Worker.LaunchNonce) != "new-nonce" {
				t.Fatal(v.Worker)
			}
			v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "new-nonce", RoomJoined: true, Reachable: true}})
			if v.Worker.State != "running" || v.Worker.ResumesAtUS != nil {
				t.Fatal(v.Worker)
			}
			app.mu.Lock()
			defer app.mu.Unlock()
			if len(app.notes) != 1 {
				t.Fatal(app.notes)
			}
		})
	}
}

func TestLimitedTryNowNeedsYouSettlesWithoutRestarting(t *testing.T) {
	a, s, app, _, _ := autoresumeActor(t, runningLimitWorker())
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("try-auth", "start"))})
	mustEvent(t, a, ActorEvent{})
	app.class = adapter.AuthRequired
	v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: errors.New("sign in")}})
	if v.Worker.State != "needs_you" || v.Worker.ResumesAtUS != nil || v.OperationID != "" {
		t.Fatal(v)
	}
	o, err := s.loadOutcome(context.Background(), "try-auth")
	if err != nil || o.Outcome != "done" {
		t.Fatal(o, err)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.starts != 1 || len(app.notes) != 0 {
		t.Fatal(app.starts, app.notes)
	}
}

func TestLimitedTryNowFinishesBeforeRetryAndStop(t *testing.T) {
	a, s, app, _, clock := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
		o.StartApp = func(context.Context, WorkerRecord) (string, error) { return "", errors.New("offline") }
	})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited}})
	v := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("try-stop", "start"))})
	if v.OperationID != "" {
		t.Fatal("Try now retained operation", v)
	}
	outcome, err := s.loadOutcome(context.Background(), "try-stop")
	if err != nil || outcome.Outcome != "done" {
		t.Fatal(outcome, err)
	}
	v = mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop-retry", "stop"))})
	if v.Worker.State != "stopped" || v.Worker.ResumesAtUS != nil || v.OperationID != "" {
		t.Fatal(v)
	}
	clock.advance(time.Hour)
	mustEvent(t, a, ActorEvent{})
	app.mu.Lock()
	defer app.mu.Unlock()
	if len(app.notes) != 0 {
		t.Fatal(app.notes)
	}
}

func TestTurnTraceNotePreservesLifecycle(t *testing.T) {
	for _, kind := range []adapter.EventKind{adapter.Idle, adapter.Limited, adapter.Error} {
		for _, note := range []string{"", "conversation file: permission denied"} {
			t.Run(fmt.Sprintf("kind=%d/note=%t", kind, note != ""), func(t *testing.T) {
				var traces []string
				a, _, _, _, _ := autoresumeActor(t, runningLimitWorker(), func(o *ActorOptions) {
					o.TraceNote = func(requestID, text string) { traces = append(traces, requestID+":"+text) }
				})
				v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: kind, RequestID: "request", TraceNote: note, Err: errors.New("native turn failed")}})
				if note == "" {
					if len(traces) != 0 {
						t.Fatalf("empty note traced: %v", traces)
					}
				} else if len(traces) != 1 || traces[0] != "request:"+note {
					t.Fatalf("trace = %v, want request diagnostic", traces)
				}
				if kind == adapter.Idle {
					if v.Worker.State != "running" || value(v.Worker.SubState) != "idle" || v.Worker.Reason != nil || v.Worker.RecoveringSinceUS != nil {
						t.Fatalf("Idle diagnostic changed lifecycle: %+v", v.Worker)
					}
				} else if kind == adapter.Limited {
					if v.Worker.State != "limited" {
						t.Fatalf("Limited diagnostic changed lifecycle: %+v", v.Worker)
					}
				} else if v.Worker.State != "recovering" {
					t.Fatalf("Error diagnostic changed lifecycle: %+v", v.Worker)
				}
			})
		}
	}
}

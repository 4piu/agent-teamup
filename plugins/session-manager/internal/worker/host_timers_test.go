package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

type clockAlarm struct {
	at      time.Time
	ch      chan time.Time
	stopped bool
}

type launchEnvironmentApp struct {
	process localruntime.ProcessIdentity
	adapter.Adapter
	launch adapter.Launch
}

func (app *launchEnvironmentApp) Start(_ context.Context, launch adapter.Launch) (<-chan adapter.Event, error) {
	app.launch = launch
	if app.process.PID != 0 {
		launch.ReportProcess(app.process)
	}
	return make(chan adapter.Event), nil
}

func (app *launchEnvironmentApp) Stop(context.Context, adapter.Subject) error { return nil }

func TestStartPassesTheCurrentSubjectAlongsideFreshLaunchCredentials(t *testing.T) {
	app := &launchEnvironmentApp{}
	w := sampleWorker()
	namespace, subject := "claude-code-session-v1", "11111111-1111-4111-8111-111111111111"
	w.SubjectNamespace, w.SubjectValue = &namespace, &subject
	actor := &Actor{app: app, options: ActorOptions{
		Now: time.Now, JoinTimeout: func() time.Duration { return time.Second },
		Timer: func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} },
		Environment: func(member, nonce string) []string {
			return []string{"TEAMUP_MANAGED_LINK=/project/.teamup/runtime/host-link.sock", "TEAMUP_MANAGED_MEMBER=" + member, "TEAMUP_MANAGED_NONCE=" + nonce}
		},
	}}
	nonce, err := actor.startApp(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	defer actor.cancelTimers()
	want := []string{"TEAMUP_MANAGED_LINK=/project/.teamup/runtime/host-link.sock", "TEAMUP_MANAGED_MEMBER=" + w.MemberID, "TEAMUP_MANAGED_NONCE=" + nonce, "TEAMUP_MANAGED_SUBJECT=" + namespace + ":" + subject}
	if len(nonce) != 64 || !reflect.DeepEqual(app.launch.Env, want) || app.launch.Subject.Namespace != namespace || app.launch.Subject.Value != subject {
		t.Fatalf("launch=%+v", app.launch)
	}
	old := nonce
	nonce, err = actor.startApp(context.Background(), w)
	if err != nil || nonce == old {
		t.Fatal("Start reused launch credentials")
	}
}

func TestWorkerReportCapturesAndClearsAppProcess(t *testing.T) {
	identity, err := localruntime.IdentifyProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	app := &launchEnvironmentApp{process: identity}
	actor := &Actor{app: app, options: ActorOptions{
		Now: time.Now, JoinTimeout: func() time.Duration { return time.Second },
		Timer: func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} },
	}}
	if actor.workerReport().AppProcess != nil {
		t.Fatal("app process reported before start")
	}
	if _, err := actor.startApp(context.Background(), sampleWorker()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(actor.cancelTimers)
	if got := actor.workerReport().AppProcess; got == nil || *got != identity {
		t.Fatalf("app process = %+v, want %+v", got, identity)
	}
	stale := identity
	stale.Started++
	app.process = stale
	if _, err := actor.startApp(context.Background(), sampleWorker()); err != nil {
		t.Fatal(err)
	}
	if actor.workerReport().AppProcess != nil {
		t.Fatal("PID reuse was reported as the running app")
	}
	actor.appProcess = &identity
	if err := actor.stopApp(context.Background(), adapter.Subject{}); err != nil {
		t.Fatal(err)
	}
	if actor.workerReport().AppProcess != nil {
		t.Fatal("app process remained after stop")
	}
}

type actorClock struct {
	mu     sync.Mutex
	now    time.Time
	alarms []*clockAlarm
}

func (c *actorClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *actorClock) Timer(d time.Duration) (<-chan time.Time, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	alarm := &clockAlarm{at: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.alarms = append(c.alarms, alarm)
	return alarm.ch, func() { c.mu.Lock(); alarm.stopped = true; c.mu.Unlock() }
}
func (c *actorClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, a := range c.alarms {
		if !a.stopped && !a.at.After(c.now) {
			a.stopped = true
			a.ch <- c.now
		}
	}
}

func timerActor(t *testing.T, w WorkerRecord, join *time.Duration) (*Actor, *HostStore, *actorApp, *actorRoom, *actorClock) {
	t.Helper()
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	app := &actorApp{}
	room := &actorRoom{}
	clock := &actorClock{now: time.Unix(10, 0)}
	a, err := NewActor(context.Background(), s, w.MemberID, app, room, ActorOptions{
		Now: clock.Now, Timer: clock.Timer, Wait: func(context.Context, time.Duration) error { return nil }, AppName: "Claude Code",
		JoinTimeout: func() time.Duration { return *join }, RecoveryWarning: func() time.Duration { return 5 * time.Second },
		StartApp: func(ctx context.Context, _ WorkerRecord) (string, error) {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > appStartTimeout {
				return "", errors.New("missing start bound")
			}
			return "nonce", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, s, app, room, clock
}

func waitWorker(t *testing.T, s *HostStore, want func(WorkerRecord) bool) WorkerRecord {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		w, err := s.loadWorker(context.Background(), "member")
		if err == nil && want(w) {
			return w
		}
		time.Sleep(time.Millisecond)
	}
	w, err := s.loadWorker(context.Background(), "member")
	t.Fatalf("worker did not reach expected state: %+v %v", w, err)
	return w
}

func TestJoinTimerStartCompletesAndRecoveryUsesRealScheduler(t *testing.T) {
	join := 10 * time.Second
	a, s, app, room, clock := timerActor(t, sampleWorker(), &join)
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))})
	// Reload only affects the next launch, not this deadline.
	join = 20 * time.Second
	clock.advance(10 * time.Second)
	waitWorker(t, s, func(w WorkerRecord) bool { return w.State == "recovering" })
	mustEvent(t, a, ActorEvent{}) // barrier after timer handling/scheduling
	room.mu.Lock()
	result := room.results["start"]
	room.mu.Unlock()
	if result.Outcome != "done" {
		t.Fatal(result)
	}
	app.mu.Lock()
	stops := app.stops
	app.mu.Unlock()
	if stops != 1 {
		t.Fatalf("Stop calls %d", stops)
	}
	clock.advance(time.Second)
	waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
	mustEvent(t, a, ActorEvent{})
	clock.advance(19 * time.Second)
	v := mustEvent(t, a, ActorEvent{})
	if v.Worker.LaunchNonce == nil {
		t.Fatal("reload did not apply to next launch")
	}
	clock.advance(time.Second)
	waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce == nil })
	mustEvent(t, a, ActorEvent{})
	clock.advance(time.Second)
	v = mustEvent(t, a, ActorEvent{})
	if v.Worker.LaunchNonce != nil {
		t.Fatal("recovery did not double backoff")
	}
	clock.advance(time.Second)
	waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "stale", RoomJoined: true, Reachable: true}})
	v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	if v.Worker.State != "running" || v.Worker.RecoveringSinceUS != nil || v.Worker.Reason != nil {
		t.Fatal(v)
	}
}

func TestJoinTimerCreateUndoesWithExactText(t *testing.T) {
	join := 10 * time.Second
	w := sampleWorker()
	a, s, _, room, clock := timerActor(t, w, &join)
	c := cmd("create", "create")
	c.Args = json.RawMessage(`{}`)
	mustEvent(t, a, ActorEvent{Command: &c})
	clock.advance(join)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		o, err := s.loadOutcome(context.Background(), "create")
		if err == nil {
			if o.Outcome != "failed" || o.Text != joinFailureText(join) {
				t.Fatal(o)
			}
			room.mu.Lock()
			result := room.results["create"]
			room.mu.Unlock()
			if result.Outcome != "failed" {
				t.Fatal(result)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("create join timeout never undid")
}

func TestRecoveryWarningAndStopCancelEveryTimer(t *testing.T) {
	join := 10 * time.Second
	a, s, _, _, clock := timerActor(t, sampleWorker(), &join)
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start", "start"))})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited, Err: errors.New("lost")}})
	clock.advance(5*time.Second + time.Nanosecond)
	waitWorker(t, s, func(w WorkerRecord) bool { return value(w.Reason) == "Can't reach Claude Code. Still trying." })
	v := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))})
	if v.Worker.State != "stopped" || v.Worker.Reason != nil {
		t.Fatal(v)
	}
	clock.advance(time.Hour)
	v = mustEvent(t, a, ActorEvent{})
	if v.Worker.State != "stopped" || v.Worker.LaunchNonce != nil {
		t.Fatal(v)
	}
}

func TestAppStartBoundUsesJoinFailurePolicy(t *testing.T) {
	for _, kind := range []string{"create", "start"} {
		t.Run(kind, func(t *testing.T) {
			w := sampleWorker()
			s, _ := openActorStore(t)
			if err := s.save(context.Background(), &w, nil); err != nil {
				t.Fatal(err)
			}
			app, room := &actorApp{}, &actorRoom{}
			a, err := NewActor(context.Background(), s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code", JoinTimeout: func() time.Duration { return 10 * time.Second }, StartApp: func(ctx context.Context, _ WorkerRecord) (string, error) {
				if d, ok := ctx.Deadline(); !ok || time.Until(d) > 15*time.Second {
					t.Error("missing native start bound")
				}
				return "", context.DeadlineExceeded
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			v := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("bounded", kind))})
			room.mu.Lock()
			result := room.results["bounded"]
			room.mu.Unlock()
			if kind == "create" {
				if result.Outcome != "failed" || result.Text != joinFailureText(10*time.Second) {
					t.Fatal(result)
				}
			} else if result.Outcome != "done" || v.Worker.State != "recovering" || v.Worker.RunSwitch != "run" {
				t.Fatal(result, v)
			}
			app.mu.Lock()
			defer app.mu.Unlock()
			if app.stops == 0 {
				t.Fatal("timed-out Start was not stopped")
			}
		})
	}
}

package worker

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

type linkLossApp struct{ actorApp }

func (*linkLossApp) Land(context.Context, string, string) error { return nil }

type linkLossLog struct {
	sync.Mutex
	lines []string
}

func (l *linkLossLog) write(s string) { l.Lock(); defer l.Unlock(); l.lines = append(l.lines, s) }
func (l *linkLossLog) snapshot() []string {
	l.Lock()
	defer l.Unlock()
	return slices.Clone(l.lines)
}
func (l *linkLossLog) count() int { l.Lock(); defer l.Unlock(); return len(l.lines) }
func linkLossActor(t *testing.T, w WorkerRecord, landed ...func(string, bool, string)) (*Actor, *HostStore, *linkLossApp, *actorClock, *linkLossLog) {
	t.Helper()
	return linkLossActorWithJoin(t, w, true, landed...)
}
func linkLossActorWithJoin(t *testing.T, w WorkerRecord, joined bool, landed ...func(string, bool, string)) (*Actor, *HostStore, *linkLossApp, *actorClock, *linkLossLog) {
	t.Helper()
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	app := &linkLossApp{}
	clock := &actorClock{now: time.Unix(10, 0)}
	logs := &linkLossLog{}
	launches := 0
	opts := ActorOptions{Landed: nil}
	if len(landed) > 0 {
		opts.Landed = landed[0]
	}
	a, err := NewActor(context.Background(), s, w.MemberID, app, &actorRoom{}, ActorOptions{
		Landed: opts.Landed, AppName: "Claude Code", Now: clock.Now, Timer: clock.Timer, Log: logs.write,
		JoinTimeout: func() time.Duration { return 10 * time.Second }, RecoveryWarning: func() time.Duration { return 5 * time.Second },
		StartApp: func(context.Context, WorkerRecord) (string, error) {
			launches++
			return fmt.Sprintf("launch-%d", launches), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	// Existing running fixtures represent a joined launch. Native Busy can
	// separately put an unjoined launch into running, as the regression below shows.
	if joined && w.State == "running" && w.LaunchNonce != nil {
		mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: value(w.LaunchNonce), RoomJoined: true, Reachable: true}})
	}
	return a, s, app, clock, logs
}
func linkLossStops(app *linkLossApp) int { app.mu.Lock(); defer app.mu.Unlock(); return app.stops }
func TestLinkLostStateTableAndNonceFence(t *testing.T) {
	for _, state := range []string{"starting", "running-idle", "running-busy", "running-busy-unjoined", "recovering-joining", "recovering-cleared", "stopped", "needs_you", "removed"} {
		for _, stale := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stale=%t", state, stale), func(t *testing.T) {
				w := sampleWorker()
				w.State = state
				w.RunSwitch = "run"
				w.LaunchNonce = stringPtr("current")
				switch state {
				case "running-idle", "running-busy":
					w.State = "running"
					w.SubState = stringPtr(state[len("running-"):])
				case "running-busy-unjoined":
					w.State = "running"
					w.SubState = stringPtr("busy")
				case "recovering-joining", "recovering-cleared":
					w.State = "recovering"
					since := int64(1)
					w.RecoveringSinceUS = &since
					if state == "recovering-cleared" {
						w.LaunchNonce = nil
					}
				case "stopped", "needs_you", "removed":
					w.LaunchNonce = nil
				}
				a, _, app, _, logs := linkLossActorWithJoin(t, w, state != "running-busy-unjoined")
				before := mustEvent(t, a, ActorEvent{})
				nonce := value(before.Worker.LaunchNonce)
				if stale || nonce == "" {
					nonce = "old"
				}
				v := mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: nonce}})
				ignored := stale || before.Worker.LaunchNonce == nil
				if ignored {
					if !reflect.DeepEqual(before.Worker, v.Worker) || linkLossStops(app) != 0 || logs.count() != 0 {
						t.Fatalf("stale loss changed worker: before=%+v after=%+v stops=%d logs=%d", before, v, linkLossStops(app), logs.count())
					}
					return
				}
				wantLogs := []string{"Managed link lost for " + w.MemberID + "; restarting Claude Code."}
				if state == "starting" || state == "recovering-joining" {
					wantLogs = append(wantLogs, "worker "+w.MemberID+": start failed: recoverable: managed link lost before joining the room")
				}
				if got := logs.snapshot(); !slices.Equal(got, wantLogs) {
					t.Fatalf("handled loss logs=%q, want %q", got, wantLogs)
				}
				if state == "running-busy" {
					if !reflect.DeepEqual(before.Worker, v.Worker) || linkLossStops(app) != 0 {
						t.Fatal("busy turn interrupted", v)
					}
					v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
				}
				if v.Worker.State != "recovering" || v.Worker.LaunchNonce != nil || v.Worker.RecoveringSinceUS == nil || linkLossStops(app) != 1 {
					t.Fatalf("loss did not stop and recover: %+v stops=%d", v, linkLossStops(app))
				}
				mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: nonce}})
				mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
				if !slices.Equal(logs.snapshot(), wantLogs) || linkLossStops(app) != 1 {
					t.Fatal("one loss caused repeated recovery")
				}
			})
		}
	}
}
func TestLinkLostDropsQueuedAndRecoversSameSubject(t *testing.T) {
	w := sampleWorker()
	w.State = "running"
	w.RunSwitch = "run"
	w.SubState = stringPtr("idle")
	w.LaunchNonce = stringPtr("old")
	w.SubjectNamespace = stringPtr("claude")
	w.SubjectValue = stringPtr("conversation-kept")
	// A queued native landing has not yet produced its take-in signal.
	drops := make(chan string, 2)
	a, s, app, clock, logs := linkLossActor(t, w, func(id string, started bool, reason string) {
		if started {
			drops <- "started"
		} else {
			drops <- id + ":" + reason
		}
	})
	mustEvent(t, a, ActorEvent{Landing: &Landing{Nonce: "old", RequestID: "queued", Prompt: "message"}})
	v := mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: "old"}})
	select {
	case got := <-drops:
		if got != "queued:Claude Code restarted before taking the message." {
			t.Fatal(got)
		}
	default:
		t.Fatal("queued landing not dropped")
	}
	if v.Worker.RunSwitch != "run" || linkLossStops(app) != 1 {
		t.Fatal(v)
	}
	clock.advance(time.Second)
	fresh := waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil && value(w.LaunchNonce) != "old" })
	v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: value(fresh.LaunchNonce), RoomJoined: true, Reachable: true}})
	if v.Worker.State != "running" || value(v.Worker.SubState) != "idle" || v.Worker.RecoveringSinceUS != nil || value(v.Worker.SubjectValue) != value(w.SubjectValue) {
		t.Fatal(v)
	}
	mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: "old"}})
	if logs.count() != 1 {
		t.Fatal("old link tore down a later launch")
	}
}
func TestLinkLostBusyAppExitOrErrorEndsPendingLoss(t *testing.T) {
	for _, kind := range []adapter.EventKind{adapter.Exited, adapter.Error} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			w := sampleWorker()
			w.State = "running"
			w.RunSwitch = "run"
			w.SubState = stringPtr("busy")
			w.LaunchNonce = stringPtr("old")
			a, _, _, _, logs := linkLossActor(t, w)
			mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: "old"}})
			v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: kind}})
			if v.Worker.State != "recovering" {
				t.Fatal(v)
			}
			mustEvent(t, a, ActorEvent{RecoveryTick: true})
			fresh := mustEvent(t, a, ActorEvent{})
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: value(fresh.Worker.LaunchNonce), RoomJoined: true, Reachable: true}})
			v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
			if v.Worker.State != "running" || logs.count() != 1 {
				t.Fatal("pending loss survived app failure/recovery", v)
			}
		})
	}
}
func TestLinkLostBeforeJoinUsesOperationPolicy(t *testing.T) {
	for _, kind := range []string{"start", "create", "add_existing", "clear"} {
		t.Run(kind, func(t *testing.T) {
			w := sampleWorker()
			if kind == "clear" {
				w.State = "running"
				w.RunSwitch = "run"
				w.SubState = stringPtr("idle")
				w.SubjectNamespace = stringPtr("claude")
				w.SubjectValue = stringPtr("old")
				w.LaunchNonce = stringPtr("old")
			}
			a, s, app, _, _ := linkLossActor(t, w)
			c := cmd("operation", kind)
			v := mustEvent(t, a, ActorEvent{Command: &c})
			if v.Worker.LaunchNonce == nil {
				t.Fatal("fixture did not launch", v)
			}
			mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: value(v.Worker.LaunchNonce)}})
			o, err := s.loadOutcome(context.Background(), c.ID)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "start" || kind == "clear" {
				if o.Outcome != "done" {
					t.Fatal(o)
				}
			} else if o.Outcome != "failed" || o.Text != joinFailureText(10*time.Second) {
				t.Fatal(o)
			}
			if linkLossStops(app) < 1 {
				t.Fatal("app not stopped")
			}
		})
	}
}

func TestLinkLostBeforeJoinKeepsWarningCycleUntilJoin(t *testing.T) {
	w := sampleWorker()
	w.State = "running"
	w.RunSwitch = "run"
	w.SubState = stringPtr("idle")
	w.LaunchNonce = stringPtr("old")
	a, s, app, clock, logs := linkLossActor(t, w)
	v := mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: "old"}})
	if v.Worker.RecoveringSinceUS == nil {
		t.Fatal("no recovery cycle", v)
	}
	since := *v.Worker.RecoveringSinceUS
	for _, delay := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		clock.advance(delay)
		fresh := waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
		v = mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: value(fresh.LaunchNonce)}})
		if v.Worker.RecoveringSinceUS == nil || *v.Worker.RecoveringSinceUS != since {
			t.Fatal("unjoined loss reset recovery cycle", v)
		}
	}
	lossLog := "Managed link lost for " + w.MemberID + "; restarting Claude Code."
	wantLogs := []string{lossLog, lossLog, "worker " + w.MemberID + ": start failed: recoverable: managed link lost before joining the room", lossLog, lossLog}
	if value(v.Worker.Reason) != "Can't reach Claude Code. Still trying." || !slices.Equal(logs.snapshot(), wantLogs) || linkLossStops(app) != 4 {
		t.Fatalf("warning/backoff did not survive unjoined losses: %+v, logs=%q", v, logs.snapshot())
	}
	clock.advance(8 * time.Second)
	fresh := waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
	v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: value(fresh.LaunchNonce), RoomJoined: true, Reachable: true}})
	if v.Worker.State != "running" || v.Worker.RecoveringSinceUS != nil {
		t.Fatal("short join ended cycle", v)
	}
	clock.advance(5 * time.Second)
	waitWorker(t, s, func(w WorkerRecord) bool { return w.RecoveringSinceUS == nil })
}

// Only confirmed detachment resets join immediately.
func TestShortJoinsPreserveRecoveryCycleAndBackoff(t *testing.T) {
	for _, kind := range []string{"link", "exit", "error"} {
		t.Run(kind, func(t *testing.T) {
			w := sampleWorker()
			w.State = "running"
			w.RunSwitch = "run"
			w.SubState = stringPtr("idle")
			w.LaunchNonce = stringPtr("old")
			a, s, _, clock, _ := linkLossActor(t, w)
			lose := func(nonce string) ActorView {
				if kind == "link" {
					return mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: nonce}})
				}
				event := adapter.Event{Kind: adapter.Exited}
				if kind == "error" {
					event.Kind = adapter.Error
				}
				return mustEvent(t, a, ActorEvent{App: &event})
			}
			v := lose("old")
			since := *v.Worker.RecoveringSinceUS
			for _, delay := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
				// The next retry must retain its growing delay, including across joins.
				clock.advance(delay - time.Millisecond)
				if v := mustEvent(t, a, ActorEvent{}); v.Worker.LaunchNonce != nil {
					t.Fatal("retry reset/early", v)
				}
				clock.advance(time.Millisecond)
				fresh := waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
				nonce := value(fresh.LaunchNonce)
				v = mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: nonce, RoomJoined: true, Reachable: true}})
				if v.Worker.RecoveringSinceUS != nil {
					t.Fatal("running timestamp must stay null", v)
				}
				clock.advance(time.Second)
				v = lose(nonce)
				if v.Worker.RecoveringSinceUS == nil || *v.Worker.RecoveringSinceUS != since {
					t.Fatal("loss reset cycle", v)
				}
				if clock.Now().UnixMicro()-since > int64(5*time.Second/time.Microsecond) && value(v.Worker.Reason) != "Can't reach Claude Code. Still trying." {
					t.Fatal("warning missing", v)
				}
			}
			clock.advance(16 * time.Second)
			fresh := waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
			nonce := value(fresh.LaunchNonce)
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: nonce, RoomJoined: true, Reachable: true}})
			clock.advance(4 * time.Second)
			// A repeated report must not move the healthy interval forward.
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: nonce, RoomJoined: true, Reachable: true}})
			mustEvent(t, a, ActorEvent{})
			clock.advance(time.Second)
			waitWorker(t, s, func(w WorkerRecord) bool { return w.RecoveringSinceUS == nil && w.Reason == nil })
			v = lose(nonce)
			if v.Worker.RecoveringSinceUS == nil || *v.Worker.RecoveringSinceUS != clock.Now().UnixMicro() {
				t.Fatal("healthy interval did not end cycle", v)
			}
			clock.advance(time.Second)
			waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
		})
	}
}

// Native Busy is allowed before the link joins; the worker state alone cannot establish link readiness.
func TestLinkLostBusyBeforeJoinUsesExitBeforeJoin(t *testing.T) {
	for _, recovery := range []bool{false, true} {
		t.Run(fmt.Sprintf("recovery=%t", recovery), func(t *testing.T) {
			w := sampleWorker()
			if recovery {
				w.State = "running"
				w.RunSwitch = "run"
				w.SubState = stringPtr("idle")
				w.LaunchNonce = stringPtr("old")
			}
			a, s, app, clock, _ := linkLossActor(t, w)
			var nonce string
			if recovery {
				mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: "old"}})
				clock.advance(time.Second)
				fresh := waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
				nonce = value(fresh.LaunchNonce)
			} else {
				c := cmd("prejoin-busy", "start")
				v := mustEvent(t, a, ActorEvent{Command: &c})
				nonce = value(v.Worker.LaunchNonce)
			}
			stops := linkLossStops(app)
			v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
			if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" {
				t.Fatal("native Busy precondition", v)
			}
			v = mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: nonce}})
			if v.Worker.State != "recovering" || v.Worker.LaunchNonce != nil || linkLossStops(app) != stops+1 {
				t.Fatalf("unjoined launch must stop without waiting for Idle: worker=%+v stops=%d", v.Worker, linkLossStops(app))
			}
			if !recovery {
				outcome, err := s.loadOutcome(context.Background(), "prejoin-busy")
				if err != nil || outcome.Outcome != "done" {
					t.Fatalf("committed start policy: %+v %v", outcome, err)
				}
			}
		})
	}
}

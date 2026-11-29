package worker

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

type landApp struct {
	*actorApp
	landErr error
}

func (a *landApp) Land(context.Context, string, string) error { return a.landErr }

type landed struct {
	id      string
	started bool
	reason  string
}

type landLog struct {
	mu  sync.Mutex
	log []landed
}

func (l *landLog) add(id string, started bool, reason string) {
	l.mu.Lock()
	l.log = append(l.log, landed{id, started, reason})
	l.mu.Unlock()
}
func (l *landLog) all() []landed {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]landed(nil), l.log...)
}

// runningLandingActor is a running worker with nonce "nonce" whose app takes landings.
func runningLandingActor(t *testing.T, app *landApp) (*Actor, *landLog) {
	t.Helper()
	w := sampleWorker()
	idle, nonce := "idle", "nonce"
	w.RunSwitch, w.State, w.SubState, w.LaunchNonce = "run", "running", &idle, &nonce
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	log := &landLog{}
	a, err := NewActor(context.Background(), s, w.MemberID, app, &actorRoom{}, ActorOptions{
		Now: func() time.Time { return time.Unix(10, 0) }, Wait: func(context.Context, time.Duration) error { return nil },
		AppName: "Claude Code", CapabilityRefusal: func(string) string { return "" },
		StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil },
		Landed:   log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, log
}

func landing(id string) ActorEvent {
	return ActorEvent{Landing: &Landing{Nonce: "nonce", RequestID: id, Prompt: "hello"}}
}
func appEvent(e adapter.Event) ActorEvent { return ActorEvent{App: &e} }

func TestTakenReportsAQueuedLandingStartedOnce(t *testing.T) {
	a, log := runningLandingActor(t, &landApp{actorApp: &actorApp{}})
	mustEvent(t, a, landing("r1"))
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "unknown"}))
	if got := log.all(); len(got) != 0 {
		t.Fatalf("reported before a take-in: %+v", got)
	}
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "r1"}))
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "r1"}))
	if got, want := log.all(), []landed{{"r1", true, ""}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// A taken landing is never dropped later.
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Exited}))
	if got := log.all(); len(got) != 1 {
		t.Fatalf("dropped after started: %+v", got)
	}
}

func TestQueuedLandingIsDroppedWhenTheAppGoesAway(t *testing.T) {
	cases := []struct {
		name   string
		app    *actorApp
		event  func(*testing.T, *Actor)
		reason string
	}{
		{"process exits", &actorApp{}, func(t *testing.T, a *Actor) { mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Exited})) }, "Claude Code restarted before taking the message."},
		{"person stops the worker", &actorApp{}, func(t *testing.T, a *Actor) { mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("stop", "stop"))}) }, "Claude Code stopped before taking the message."},
		{"app needs the person", &actorApp{class: adapter.AuthRequired}, func(t *testing.T, a *Actor) {
			mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Error, Err: errors.New("signed out")}))
		}, "Claude Code needs you."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, log := runningLandingActor(t, &landApp{actorApp: tc.app})
			mustEvent(t, a, landing("r1"))
			mustEvent(t, a, landing("r2"))
			tc.event(t, a)
			got := log.all()
			if len(got) != 2 || got[0].started || got[1].started || got[0].reason != tc.reason || got[1].reason != tc.reason {
				t.Fatalf("got %+v", got)
			}
			ids := map[string]bool{got[0].id: true, got[1].id: true}
			if !ids["r1"] || !ids["r2"] {
				t.Fatalf("got %+v", got)
			}
			// Once dropped, a late take-in signal does not revive it.
			mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "r1"}))
			if len(log.all()) != 2 {
				t.Fatalf("late signal reported: %+v", log.all())
			}
		})
	}
}

func TestRefusedLandingIsNeverReported(t *testing.T) {
	a, log := runningLandingActor(t, &landApp{actorApp: &actorApp{}, landErr: errors.New("Claude input is unavailable")})
	if _, err := a.Handle(context.Background(), landing("r1")); err == nil {
		t.Fatal("refusal expected")
	}
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "r1"}))
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Exited}))
	if got := log.all(); len(got) != 0 {
		t.Fatalf("reported: %+v", got)
	}
}

// AT-346 OQ-5: a turn that ended without taking a queued landing drops that
// landing once, and the worker stays running.
func TestDroppedReportsAQueuedLandingNotStartedOnce(t *testing.T) {
	a, log := runningLandingActor(t, &landApp{actorApp: &actorApp{}})
	mustEvent(t, a, landing("r1"))
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Dropped, RequestID: "unknown"}))
	if got := log.all(); len(got) != 0 {
		t.Fatalf("reported for an unknown landing: %+v", got)
	}
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Dropped, RequestID: "r1"}))
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Dropped, RequestID: "r1"}))
	want := []landed{{"r1", false, "Claude Code ended the turn before taking the message."}}
	if got := log.all(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// A dropped landing is never reported taken afterwards.
	mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "r1"}))
	if got := log.all(); len(got) != 1 {
		t.Fatalf("taken after dropped: %+v", got)
	}
	if v := mustEvent(t, a, ActorEvent{}).Worker; v.State != "running" {
		t.Fatalf("state=%s", v.State)
	}
}

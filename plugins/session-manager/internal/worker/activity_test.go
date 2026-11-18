package worker

import (
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"testing"
	"time"
)

func TestWorkerviewActivityBurstAndTerminal(t *testing.T) {
	w := sampleWorker()
	w.State, w.RunSwitch = "running", "run"
	busy := "busy"
	w.SubState = &busy
	join := time.Second
	a, _, _, room, clock := timerActor(t, w, &join)
	mustEvent(t, a, ActorEvent{Connected: true})
	for _, text := range []string{"Running first", "Editing last.go"} {
		v := text
		mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Activity, Activity: &v}})
	}
	room.mu.Lock()
	n := len(room.activities)
	room.mu.Unlock()
	if n != 2 {
		t.Fatalf("connect plus first change: %d", n)
	}
	clock.advance(time.Second)
	deadline := time.Now().Add(time.Second)
	for {
		room.mu.Lock()
		n = len(room.activities)
		var last *string
		if n > 0 {
			last = room.activities[n-1]
		}
		room.mu.Unlock()
		if n == 3 && last != nil && *last == "Editing last.go" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no trailing latest: %d %v", n, last)
		}
		time.Sleep(time.Millisecond)
	}
	pending := "Running must-be-dropped"
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Activity, Activity: &pending}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
	room.mu.Lock()
	immediate := len(room.activities) == 4 && room.activities[3] == nil
	room.mu.Unlock()
	if !immediate {
		t.Fatal("terminal null was not sent before advancing the throttle clock")
	}
	clock.advance(time.Second)
	mustEvent(t, a, ActorEvent{Heartbeat: true})
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.activities) != 4 || room.activities[3] != nil {
		t.Fatal("terminal clear", room.activities)
	}
}

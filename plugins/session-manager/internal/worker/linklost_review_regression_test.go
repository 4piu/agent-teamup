package worker

import (
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"testing"
	"time"
)

func TestReviewLinkLostBusyBeforeJoin(t *testing.T) {
	w := sampleWorker()
	a, _, app, _, _ := linkLossActor(t, w)
	c := cmd("start-review", "start")
	v := mustEvent(t, a, ActorEvent{Command: &c})
	nonce := value(v.Worker.LaunchNonce)
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" {
		t.Fatal("busy prerequisite", v)
	}
	v = mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: nonce}})
	if v.Worker.State != "recovering" || v.Worker.LaunchNonce != nil || linkLossStops(app) != 1 {
		t.Fatalf("L-2 unjoined launch retained after link loss: state=%s sub=%s nonce=%s stops=%d", v.Worker.State, value(v.Worker.SubState), value(v.Worker.LaunchNonce), linkLossStops(app))
	}
}
func TestReviewStableJoinedBusyCycleEnds(t *testing.T) {
	w := sampleWorker()
	w.State = "running"
	w.RunSwitch = "run"
	w.SubState = stringPtr("idle")
	w.LaunchNonce = stringPtr("old")
	a, s, _, clock, _ := linkLossActor(t, w)
	v := mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: "old"}})
	original := *v.Worker.RecoveringSinceUS
	clock.advance(time.Second)
	fresh := waitWorker(t, s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
	nonce := value(fresh.LaunchNonce)
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: nonce, RoomJoined: true, Reachable: true}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	clock.advance(5 * time.Second)
	v = mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error}})
	if v.Worker.State != "recovering" || v.Worker.RecoveringSinceUS == nil || *v.Worker.RecoveringSinceUS == original || *v.Worker.RecoveringSinceUS != clock.Now().UnixMicro() {
		t.Fatalf("healthy busy join did not end cycle: %+v", v.Worker)
	}
}

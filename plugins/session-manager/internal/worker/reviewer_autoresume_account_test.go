package worker

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestReviewerFreeTurnWakesLimitedPeerFromIdle(t *testing.T) {
	for _, prior := range []string{"busy", "idle"} {
		t.Run(prior, func(t *testing.T) {
			a, _, _, _, _ := autoresumeActor(t, runningLimitWorker())
			wb := runningLimitWorker()
			wb.MemberID = "source"
			wb.SubState = stringPtr(prior)
			b, _, _, _, _ := autoresumeActor(t, wb)
			h := &Host{actors: map[string]*Actor{"member": a, "source": b}}
			h.registerAccountResume(context.Background(), b, "source", wb.Adapter)
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
			// A Claude self-start has no Teamup Land call (the only managed
			// source of Busy), but its free result still reports Idle.
			mustEvent(t, b, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
			v := mustEvent(t, a, ActorEvent{})
			if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" {
				t.Fatalf("free turn from %s left peer %s/%s, want running/busy", prior, v.Worker.State, value(v.Worker.SubState))
			}
		})
	}
}

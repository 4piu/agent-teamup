package worker

import (
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"testing"
)

// An authenticated busy launch may finish its current turn after link loss,
// but its next Idle must still consume the pending restart (host.md section 11).
func TestReviewerClaudeStopQueuedLandingDoesNotMaskLinkLoss(t *testing.T) {
	for _, row := range []struct {
		name          string
		queued, stale bool
	}{
		{"queued/current loss", true, false},
		{"unqueued/current loss", false, false},
		{"queued/stale loss", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := sampleWorker()
			w.State, w.RunSwitch, w.SubState, w.LaunchNonce = "running", "run", stringPtr("busy"), stringPtr("current")
			a, _, app, _, _ := linkLossActor(t, w)
			if row.queued {
				mustEvent(t, a, ActorEvent{Landing: &Landing{Nonce: "current", RequestID: "next", Prompt: "queued message"}})
			}
			nonce := "current"
			if row.stale {
				nonce = "old"
			}
			mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: nonce}})
			if n := linkLossStops(app); n != 0 {
				t.Fatalf("busy turn interrupted early: stops=%d", n)
			}
			v := mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
			if row.stale {
				if v.Worker.State != "running" || value(v.Worker.SubState) != "busy" || linkLossStops(app) != 0 {
					t.Fatalf("stale loss changed queued work: %+v", v.Worker)
				}
			} else if v.Worker.State != "recovering" || v.Worker.LaunchNonce != nil || linkLossStops(app) != 1 {
				t.Fatalf("Idle swallowed pending link-loss recovery: state=%s sub=%s nonce=%s stops=%d", v.Worker.State, value(v.Worker.SubState), value(v.Worker.LaunchNonce), linkLossStops(app))
			}
		})
	}
}

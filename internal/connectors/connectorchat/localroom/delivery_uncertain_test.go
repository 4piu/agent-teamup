package localroom

import (
	"testing"
	"time"
)

// The three own-session ports have different identity policies, but all must
// retry without advancing the actor's clock to the next fetch check (§4).
func TestDeliveryActorOwnUncertaintyReevaluatesImmediately(t *testing.T) {
	for _, tc := range []struct {
		app  string
		mode ReplayMode
	}{
		{"CodexOwn", ReplayNewID},
		{"OpenCodeOwn", ReplaySameID},
		{"ClaudeCodeOwn", ReplayNewID},
	} {
		t.Run(tc.app, func(t *testing.T) {
			f := newActorFixture(t)
			if tc.mode == ReplaySameID {
				f.actor.port = sameIDActorPort{f.port}
			}
			f.port.outcome = DeliveryUncertain
			f.add("urgent", 40)
			f.actor.step(f.room.ctx, f.now)
			select {
			case event := <-f.actor.events:
				if event.kind != "native" || event.result.Outcome != DeliveryUncertain {
					t.Fatalf("first outcome = %+v", event)
				}
				f.actor.handle(f.room.ctx, event)
			case <-time.After(time.Second):
				t.Fatal("first native result missing")
			}
			f.actor.workers.Wait()
			first := *f.actor.record.Batch
			if !f.actor.nextCheck.After(f.now) || f.actor.record.DeliveredThrough != 0 {
				t.Fatal("fixture must retain uncertain mail before the next check")
			}
			f.port.outcome = DeliveryAccepted
			f.pump() // Same clock instant: no timer tick or state hint.
			if f.port.submissions != 2 || f.actor.record.DeliveredThrough != 1 || f.actor.record.Batch != nil {
				t.Fatalf("uncertain mail waited for the fetch check: submissions=%d record=%+v", f.port.submissions, f.actor.record)
			}
			replay := f.port.prompts[1]
			if (replay.BatchID == first.ID) != (tc.mode == ReplaySameID) {
				t.Fatalf("replay identity: first=%s second=%s mode=%v", first.ID, replay.BatchID, tc.mode)
			}
		})
	}
}

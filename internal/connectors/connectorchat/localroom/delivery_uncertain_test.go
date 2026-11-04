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
				// The real routes wait 30–60 s before this outcome. Simulate
				// that wait, with the next fetch check still in the future.
				f.now = f.now.Add(30 * time.Second)
				f.actor.nextCheck = f.now.Add(time.Second)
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

func TestDeliveryActorImmediateUncertaintyWaitsFromSubmitStart(t *testing.T) {
	f := newActorFixture(t)
	f.port.outcome = DeliveryUncertain
	f.add("urgent", 40)
	f.pump()
	start := f.now
	for _, elapsed := range []time.Duration{0, 999 * time.Millisecond} {
		f.now = start.Add(elapsed)
		f.pump()
		if f.port.submissions != 1 {
			t.Fatalf("immediate uncertainty retried at %s: submissions=%d", elapsed, f.port.submissions)
		}
	}
	f.now = start.Add(time.Second)
	f.pump()
	if f.port.submissions != 2 {
		t.Fatalf("retry missing at exactly one interval: submissions=%d", f.port.submissions)
	}
}

func TestDeliveryActorRepeatedImmediateUncertaintyIsBounded(t *testing.T) {
	f := newActorFixture(t)
	f.port.outcome = DeliveryUncertain
	f.add("urgent", 40)
	start := f.now
	for tick := 0; tick <= 20; tick++ {
		f.now = start.Add(time.Duration(tick) * 500 * time.Millisecond)
		f.pump()
		// Fetch interval 1 s, low delay 2 s: two hand-overs one interval apart,
		// then one per low delay from the start of the previous one (R-6, R-8).
		want := 1
		if tick >= 2 {
			want = 2 + (tick-2)/4
		}
		if f.port.submissions != want {
			t.Fatalf("at half-interval %d: submissions=%d, want %d", tick, f.port.submissions, want)
		}
	}
}

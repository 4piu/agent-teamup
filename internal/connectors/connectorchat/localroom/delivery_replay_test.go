package localroom

import (
	"testing"
	"time"
)

func (*actorPort) ReplayMode() ReplayMode { return ReplayNewID }

type sameIDActorPort struct{ *actorPort }

func (sameIDActorPort) ReplayMode() ReplayMode { return ReplaySameID }

func TestP4dDeliveryActorSameIDReplayAcrossUncertaintyAndRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		f := newActorFixture(t)
		f.actor.port = sameIDActorPort{f.port}
		f.port.outcome = DeliveryUncertain
		f.add("urgent", 40)
		f.pump()
		first := *f.actor.record.Batch
		if restart {
			f.newActor()
			f.actor.port = sameIDActorPort{f.port}
		}
		f.now = f.now.Add(2 * time.Second)
		f.pump()
		if f.actor.record.Batch == nil || f.actor.record.Batch.ID != first.ID || f.actor.record.Batch.Attempt != first.Attempt+1 {
			t.Fatalf("replayed batch identity/attempt = %+v, first = %+v", f.actor.record.Batch, first)
		}
		f.port.outcome = DeliveryAccepted
		f.actor.handle(f.room.ctx, deliveryEvent{kind: "native", id: first.ID, generation: f.actor.generation, result: DeliveryResult{Outcome: DeliveryAccepted}})
		f.pump()
		if f.port.submissions != 2 || f.port.prompts[0].BatchID != first.ID || f.port.prompts[1].BatchID != first.ID || f.actor.record.Batch != nil || f.actor.record.DeliveredThrough != 1 {
			t.Fatalf("restart=%v, first=%+v, submissions=%+v, record=%+v", restart, first, f.port.prompts, f.actor.record)
		}
	}
}

func TestP4dDeliveryActorOtherPortsReplayUnderNewID(t *testing.T) {
	f := newActorFixture(t)
	f.port.outcome = DeliveryUncertain
	f.add("urgent", 40)
	f.pump()
	first := f.actor.record.Batch.ID
	f.port.outcome = DeliveryAccepted
	f.now = f.now.Add(2 * time.Second)
	f.pump()
	if f.port.submissions != 2 || f.port.prompts[1].BatchID == first || f.actor.record.DeliveredThrough != 1 {
		t.Fatalf("new-ID replay: %+v, record=%+v", f.port.prompts, f.actor.record)
	}
}

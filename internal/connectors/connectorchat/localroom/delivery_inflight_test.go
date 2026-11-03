package localroom

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"testing"
	"time"
)

// gatedPort holds Submit open, as a managed landing is between `queued` and
// the host's land_started.
type gatedPort struct {
	*actorPort
	gate chan struct{}
}

func (p gatedPort) Submit(ctx context.Context, prompt connectorchat.Prompt, urgent bool) DeliveryResult {
	select {
	case <-p.gate:
	case <-ctx.Done():
		return DeliveryResult{Outcome: DeliveryUncertain, Err: ctx.Err()}
	}
	return p.actorPort.Submit(ctx, prompt, urgent)
}

// SEENSTART B-1, B-4: while the landing is in flight the batch stays in the
// record, delivered_through doesn't move and no Seen is queued; the batch is
// accepted, and Seen queued, only when the landing settles as accepted.
func TestDeliveryActorInFlightLandingIsNotSeenUntilAccepted(t *testing.T) {
	f := newActorFixture(t)
	gate := make(chan struct{})
	f.actor.port = gatedPort{f.port, gate}
	f.port.outcome = DeliveryAccepted
	f.add("urgent", 40)
	f.actor.step(f.room.ctx, f.now)
	if !f.actor.nativeActive {
		t.Fatal("the landing never started")
	}
	f.actor.step(f.room.ctx, f.now.Add(time.Hour))
	if f.actor.record.Batch == nil || f.actor.record.DeliveredThrough != 0 || len(f.actor.record.SeenPending) != 0 || f.port.submissions != 0 {
		t.Fatalf("an in-flight batch changed the record: %+v submissions=%d", f.actor.record, f.port.submissions)
	}
	close(gate)
	f.pump()
	if f.actor.record.Batch != nil || f.actor.record.DeliveredThrough != 1 {
		t.Fatalf("the taken landing wasn't accepted: %+v", f.actor.record)
	}
}

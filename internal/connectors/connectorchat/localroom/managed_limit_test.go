package localroom

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type managedMailPort struct {
	*actorPort
	reports int
}

func (p *managedMailPort) ReportMailWaiting(context.Context) error {
	p.reports++
	return nil
}

func TestManagedLimitMailWaitingOncePerHold(t *testing.T) {
	f := newActorFixture(t)
	port := &managedMailPort{actorPort: f.port}
	f.actor.port = port
	worker := &connectorchat.MemberWorker{State: "limited"}
	f.room.contextSnapshot.Members[0].Worker = worker
	f.pump()
	if port.reports != 0 {
		t.Fatal("reported waiting mail in an empty room")
	}
	f.pause(true)
	f.add("urgent", 10)
	f.pump()
	if port.reports != 0 {
		t.Fatal("reported mail while delivery was paused")
	}
	f.pause(false)
	f.pump()
	f.pump()
	if port.reports != 1 || f.port.submissions != 0 || f.actor.record.DeliveredThrough != 0 {
		t.Fatalf("limited state reports=%d submissions=%d through=%d", port.reports, f.port.submissions, f.actor.record.DeliveredThrough)
	}
	worker.State = "running"
	f.pump()
	worker.State = "limited"
	f.add("urgent", 10)
	f.pump()
	if port.reports != 2 || f.port.submissions != 1 || f.actor.record.DeliveredThrough != 1 {
		t.Fatalf("second hold reports=%d submissions=%d through=%d", port.reports, f.port.submissions, f.actor.record.DeliveredThrough)
	}
}

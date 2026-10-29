package localroom

import (
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/messagewire"
)

func pendingRebuildFixture(t *testing.T) (*actorFixture, int64) {
	t.Helper()
	f := newActorFixture(t)
	f.port.outcome = DeliveryUncertain
	f.add("urgent", 400)
	f.pump()
	f.actor.workers.Wait()
	bare := int64(f.port.EncodedSize(f.port.prompts[0]))
	if bare < 512 {
		t.Fatal("fixture must permit a valid stored budget", bare)
	}
	return f, bare
}
func addCurrentSeenForRebuild(f *actorFixture) {
	f.room.mu.Lock()
	f.room.contextSnapshot.Members = append(f.room.contextSnapshot.Members, connectorchat.Member{ID: "reader", DisplayName: strings.Repeat("r", 64)})
	f.room.mu.Unlock()
	at := "2026-10-29T01:00:00Z"
	f.backend.mu.Lock()
	f.backend.messages[0].ReadState = []messagewire.ReadState{{MemberID: "reader", SeenAt: &at}}
	f.backend.mu.Unlock()
}

func TestDeliveryActorReplayDropsSeenAfterStoredBudgetOverflow(t *testing.T) {
	f, bare := pendingRebuildFixture(t)
	r := f.actor.record.Clone()
	r.Batch.BatchBytes = bare + 1
	f.actor.save(f.room.ctx, r, "")
	addCurrentSeenForRebuild(f)
	f.port.outcome = DeliveryAccepted
	f.newActor()
	f.pump()
	if f.port.submissions != 2 || f.actor.record.DeliveredThrough != 1 || strings.Contains(f.port.prompts[len(f.port.prompts)-1].Text, "Seen by") {
		t.Fatalf("overflow did not drop Seen and complete: submissions=%d record=%+v prompts=%v", f.port.submissions, f.actor.record, f.port.prompts)
	}
}
func TestDeliveryActorReplayDropsSeenAfterRouteCapacityOverflow(t *testing.T) {
	f, bare := pendingRebuildFixture(t)
	f.port.capacity = bare + 1
	addCurrentSeenForRebuild(f)
	f.port.outcome = DeliveryAccepted
	f.newActor()
	f.pump()
	if f.port.submissions != 2 || f.actor.record.DeliveredThrough != 1 || strings.Contains(f.port.prompts[len(f.port.prompts)-1].Text, "Seen by") {
		t.Fatalf("route overflow did not drop Seen: submissions=%d record=%+v", f.port.submissions, f.actor.record)
	}
}
func TestDeliveryActorReplayAllowsNameGrowthPastStoredBudget(t *testing.T) {
	f, bare := pendingRebuildFixture(t)
	r := f.actor.record.Clone()
	r.Batch.BatchBytes = bare + 1
	f.actor.save(f.room.ctx, r, "")
	f.room.mu.Lock()
	f.room.contextSnapshot.Members = append(f.room.contextSnapshot.Members, connectorchat.Member{ID: "other", DisplayName: strings.Repeat("n", 64)})
	f.room.mu.Unlock()
	f.port.outcome = DeliveryAccepted
	f.newActor()
	f.pump()
	if f.port.submissions != 2 || f.actor.record.DeliveredThrough != 1 {
		t.Fatalf("name growth was not admitted: submissions=%d record=%+v", f.port.submissions, f.actor.record)
	}
	prompt := f.port.prompts[len(f.port.prompts)-1]
	if int64(f.port.EncodedSize(prompt)) <= bare+1 || !strings.Contains(prompt.Text, strings.Repeat("n", 64)) {
		t.Fatal("fixture did not exceed stored budget with current name", prompt.Text)
	}
}
func TestDeliveryActorReplayOverCapacityRefusesThenReplansAtNextEvaluation(t *testing.T) {
	f, bare := pendingRebuildFixture(t)
	addCurrentSeenForRebuild(f)
	f.port.capacity = bare - 1
	f.newActor()
	f.pump()
	if f.port.submissions != 1 || f.actor.record.Batch != nil || f.actor.record.DeliveredThrough != 0 || len(f.actor.record.SeenPending) != 0 {
		t.Fatalf("over-capacity replay did not refuse without advance: submissions=%d record=%+v", f.port.submissions, f.actor.record)
	}
	f.port.capacity = 49152
	f.port.outcome = DeliveryAccepted
	f.now = f.now.Add(time.Second)
	f.pump()
	if f.port.submissions != 2 || f.actor.record.DeliveredThrough != 1 {
		t.Fatalf("next due evaluation did not re-plan: submissions=%d record=%+v", f.port.submissions, f.actor.record)
	}
}

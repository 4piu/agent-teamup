package hold

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"testing"
	"time"
)

type reviewHoldEpochSource struct{ *holdPolicyWakeFixture }

func (r reviewHoldEpochSource) Snapshot(context.Context) (map[string]any, error) {
	return map[string]any{"room_instructions": r.policy, "members": []any{map[string]any{"id": r.Attachment().MemberID, "authority_epoch": r.Attachment().AuthorityEpoch + 1, "kind": "agent", "membership": "active", "presence": "online", "delivery_paused": false, "activity": map[string]any{"status": "idle", "historical": false, "observed_at": "2026-10-16T07:00:00Z"}}}}, nil
}
func reviewHoldHintFixture() (*holdPolicyWakeFixture, *managedWakePump, *int) {
	r := &holdPolicyWakeFixture{holdFakeRoom: newHoldFakeRoom(), activity: "idle"}
	r.policy = holdTestPolicy(1, "body")
	r.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: r.policy.Clone(), SessionGeneration: 1}
	stream := &managedStream{pending: map[uint64]chan managedFrame{}}
	calls := new(int)
	stream.encode = func(frame managedFrame) error {
		*calls++
		go stream.resolve(managedFrame{ID: frame.ID, InputID: frame.InputID, Outcome: "outcome_unknown", Code: "uncertain", Summary: "may have executed"})
		return nil
	}
	return r, newManagedWakePump(r, stream, map[string]ManagedMethod{"start": {MethodID: "fixture/start", NativeAction: "start", ResponseKind: "queued"}}, "fixture", "idle"), calls
}
func TestReviewHoldPolicyHintSameRevisionIsNotRetried(t *testing.T) {
	r, pump, calls := reviewHoldHintFixture()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	pump.submitPolicy(ctx, r, r.pendingPolicy.Clone())
	pump.submitPolicy(ctx, r, r.pendingPolicy.Clone())
	if *calls != 1 {
		t.Fatalf("same room/revision/session attempted %d times after uncertainty, want 1", *calls)
	}
}
func TestReviewHoldPolicyHintRejectsSupersededAuthorityEpoch(t *testing.T) {
	r, pump, calls := reviewHoldHintFixture()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	pump.submitPolicy(ctx, reviewHoldEpochSource{r}, r.pendingPolicy.Clone())
	if *calls != 0 {
		t.Fatal("native hint submitted after core authority epoch superseded attachment")
	}
}
func TestReviewHoldStaleGenerationCannotConsumePendingPolicy(t *testing.T) {
	policy := holdTestPolicy(2, "same body")
	p := holdPresentation{}
	p.captureRoomPolicy(policy, &connectorchat.PresentedRoomInstructions{Instructions: policy.Clone(), SessionGeneration: 2})
	p.consumeRoomPolicy(&connectorchat.PresentedRoomInstructions{Instructions: policy.Clone(), SessionGeneration: 1})
	if p.pendingRoomPolicy == nil {
		t.Fatal("generation-1 result cleared generation-2 pending policy")
	}
}

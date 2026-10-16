package claude

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"testing"
)

type reviewClaudeEpochSource struct{ *claudePolicyWakeFixture }

func (r reviewClaudeEpochSource) Snapshot(context.Context) (map[string]any, error) {
	return map[string]any{"room_instructions": r.policy.Instructions, "members": []any{map[string]any{"id": r.Attachment().MemberID, "authority_epoch": r.Attachment().AuthorityEpoch + 1, "kind": "agent", "membership": "active", "presence": "online", "delivery_paused": false, "activity": map[string]any{"status": "idle", "historical": false, "observed_at": "2026-10-16T07:00:00Z"}}}}, nil
}
func TestReviewClaudePolicyHintSameRevisionIsNotRetried(t *testing.T) {
	r := &claudePolicyWakeFixture{deliveryRoom: newDeliveryRoomFor(testSessionID, "mem_claude"), activity: "idle", online: true}
	r.policy = &connectorchat.PresentedRoomInstructions{Instructions: *claudeTestPolicy(1, "body"), SessionGeneration: 1}
	target := &fakeNativeDriver{}
	var hints claudePolicyHints
	hints.submit(context.Background(), r, target, r.policy.Clone(), nil)
	hints.submit(context.Background(), r, target, r.policy.Clone(), nil)
	if len(target.texts) != 1 {
		t.Fatalf("same room/revision/session attempted %d times, want 1", len(target.texts))
	}
}
func TestReviewClaudePolicyHintRejectsSupersededAuthorityEpoch(t *testing.T) {
	r := &claudePolicyWakeFixture{deliveryRoom: newDeliveryRoomFor(testSessionID, "mem_claude"), activity: "idle", online: true}
	r.policy = &connectorchat.PresentedRoomInstructions{Instructions: *claudeTestPolicy(1, "body"), SessionGeneration: 1}
	target := &fakeNativeDriver{}
	var hints claudePolicyHints
	hints.submit(context.Background(), reviewClaudeEpochSource{r}, target, r.policy.Clone(), nil)
	if len(target.texts) != 0 {
		t.Fatalf("native hint submitted after core authority epoch superseded attachment")
	}
}

package hold

import (
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"testing"
)

func TestReviewHoldOldRoomResultCannotConsumeReplacementWithSameLocalGeneration(t *testing.T) {
	policy := holdTestPolicy(2, "same whole body")
	first := newHoldFakeRoom()
	first.policy = policy
	first.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: policy.Clone(), SessionGeneration: 1}
	replacement := newHoldFakeRoom()
	replacement.policy = policy
	replacement.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: policy.Clone(), SessionGeneration: 1}
	var cache holdPresentation
	cache.capture(first)
	oldResult := cache.pendingRoomPolicy.Clone()
	cache.capture(replacement)
	cache.consumeRoomPolicy(oldResult)
	if cache.pendingRoomPolicy == nil || replacement.PendingRoomInstructions() == nil {
		t.Fatal("old Room generation-1 result consumed replacement Room generation-1 pending body/signal")
	}
}

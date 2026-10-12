package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestReviewB4R3PartialKeepDoesNotHandBackAnUnprovedWorker(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_review_partial_keep", "thread-review-partial-keep")
	const control = "ctl_review_partial_keep"
	removeWith(t, s, control, b, ConversationKeep)
	worker, err := s.LinkResource(ctx, control, 1, ResourceProcess, "exact-old-worker-process", ActionStop)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseUnresolved(ctx, control, 1, worker, CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	result, err := s.FinishRemoval(ctx, control, json.RawMessage(`{}`))
	if err != nil || result.Outcome != "partial" {
		t.Fatalf("partial result = %+v %v", result, err)
	}
	_, _, _, err = s.CreateEnroll(ctx, scopedEnroll("cmd_review_partial_successor", b.NativeLocator))
	if !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("partial keep handed conversation to a successor despite unproved old worker: %v", err)
	}
}

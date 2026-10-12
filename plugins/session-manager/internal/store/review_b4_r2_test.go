package store

import (
	"context"
	"errors"
	"testing"
)

func TestReviewB4R2LateNativeHandleCoveredByOpenRemoval(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	request := spawn("cmd_review_late_coverage")
	request.ProfileSnapshot = scopedEnroll("unused", "unused").ProfileSnapshot
	b, _, _, err := s.CreateSpawn(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	const control = "ctl_review_late_coverage"
	removeWith(t, s, control, b, ConversationKeep)
	const locator = "thread-review-late-coverage"
	if err := s.SetNativeIdentity(ctx, request.CommandID, "codex", locator); !errors.Is(err, ErrCutOff) {
		t.Fatal(err)
	}
	links, err := s.ObligationLinks(ctx, control, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.Kind == ResourceNativeSession && link.Identity == NativeSessionIdentity("codex-app-server", ownershipStore, locator) {
			return
		}
	}
	t.Fatalf("open removal has no link for returned native handle: %+v", links)
}

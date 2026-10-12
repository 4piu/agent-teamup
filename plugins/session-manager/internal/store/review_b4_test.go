package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestReviewB4ReusedResourceIsRefencedBeforeD9(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_review_owner1", "thread-review-refence")
	removeWith(t, s, "ctl_review_keep1", b, ConversationKeep)
	if _, err := s.FinishRemoval(ctx, "ctl_review_keep1", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	b2 := ownedConversation(t, s, "cmd_review_owner2", "thread-review-refence")
	removeWith(t, s, "ctl_review_keep2", b2, ConversationKeep)
	cleanupControl(t, s, "ctl_review_d9_sibling")
	resource, err := s.LinkResource(ctx, "ctl_review_d9_sibling", 1, ResourceNativeSession, NativeSessionIdentity("codex-app-server", ownershipStore, b2.NativeLocator), ActionArchive)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseUnresolved(ctx, "ctl_review_d9_sibling", 1, resource, CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_review_keep2", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_review_owner3", b2.NativeLocator)); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("successor adopted across D9 on reused resource: %v", err)
	}
}

func TestReviewB4SameBindingClaimHonorsFence(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_review_same_owner", "thread-review-same")
	cleanupControl(t, s, "ctl_review_fence")
	resource, err := s.LinkResource(ctx, "ctl_review_fence", 1, ResourceNativeSession, NativeSessionIdentity("codex-app-server", ownershipStore, b.NativeLocator), ActionRetain)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseUnresolved(ctx, "ctl_review_fence", 1, resource, CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := claimOwnershipTx(ctx, tx, b, b.NativeLocator); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("same binding bypassed D9 fence: %v", err)
	}
}

func TestReviewB4ArchiveCanBeRetriedInANewConfirmedRevision(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_review_archive", "thread-review-archive")
	removeWith(t, s, "ctl_review_archive", b, ConversationArchive)
	resource := nativeResource(t, s, b.NativeLocator)
	attempt, err := s.BeginAttempt(ctx, resource, ActionArchive, "effect")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, attempt.ID, "failed", false, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDispositionNoEffect(ctx, "ctl_review_archive", 1, resource, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_review_archive", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	o := ownership(t, s, b.NativeLocator)
	control, replay, err := s.AdmitDispositionUpgrade(ctx, "ctl_review_archive", 1, o.Revision, ConversationArchive)
	if err != nil || replay || control.Revision != 2 {
		t.Fatalf("fresh confirmed retry after definite no-effect: %+v %v %v", control, replay, err)
	}
}

func TestReviewB4LateSpawnLocatorRemainsFenced(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	request := spawn("cmd_review_late_locator")
	request.ProfileSnapshot = scopedEnroll("unused", "unused").ProfileSnapshot
	b, _, _, err := s.CreateSpawn(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	removeWith(t, s, "ctl_review_late_locator", b, ConversationKeep)
	if err := s.SetNativeIdentity(ctx, request.CommandID, "codex", "thread-review-late"); !errors.Is(err, ErrCutOff) {
		t.Fatalf("late ordinary claim = %v", err)
	}
	// A refused ordinary claim must not discard the known returned native
	// handle. B4 promises a fenced late creator, not an ownership claim.
	fenced, err := s.ResourceFenced(ctx, ResourceNativeSession, NativeSessionIdentity("codex-app-server", ownershipStore, "thread-review-late"))
	if err != nil || !fenced {
		t.Fatalf("late returned locator has no durable native-session fence: fenced=%v err=%v", fenced, err)
	}
}

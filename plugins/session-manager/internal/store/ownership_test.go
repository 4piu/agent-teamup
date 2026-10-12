package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

const ownershipStore = "/fixture/codex-home"

func scopedEnroll(command, locator string) EnrollRequest {
	request := enroll(command, locator)
	request.ProfileSnapshot = json.RawMessage(`{"model":"terra","reasoning_effort":"medium","sandbox":"danger-full-access","native_store":"` + ownershipStore + `"}`)
	return request
}

// ownedConversation enrolls a binding on a scoped conversation and ends its
// enroll, so a removal can finish.
func ownedConversation(t *testing.T, s *Store, command, locator string) Binding {
	t.Helper()
	ctx := context.Background()
	b, _, _, err := s.CreateEnroll(ctx, scopedEnroll(command, locator))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, command, "failed", Patch{FailureCode: "fixture", FailureSummary: "fixture"}); err != nil {
		t.Fatal(err)
	}
	return b
}

func removeWith(t *testing.T, s *Store, controlID string, b Binding, conversation string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := s.AdmitRemoval(ctx, controlID, b.ID, "operator", json.RawMessage(`{"conversation":"`+conversation+`"}`), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkControlCoreRetired(ctx, controlID); err != nil {
		t.Fatal(err)
	}
}

// verifiedStore is a store with every candidate disposition registered as
// verified, as a fake-backed route is in tests.
func verifiedStore(t *testing.T) *Store {
	t.Helper()
	s := testStore(t, testProjectID)
	s.SetDispositionSupport(func(string, string) bool { return true })
	return s
}

func ownership(t *testing.T, s *Store, locator string) Ownership {
	t.Helper()
	o, found, err := getOwnershipTx(context.Background(), s.db, "codex-app-server", ownershipStore, locator)
	if err != nil || !found {
		t.Fatalf("ownership %s: %v %v", locator, found, err)
	}
	return o
}

func nativeResource(t *testing.T, s *Store, locator string) string {
	t.Helper()
	var id string
	if err := s.db.QueryRow(`SELECT resource_id FROM cleanup_resources WHERE kind='native_session' AND identity=?`,
		NativeSessionIdentity("codex-app-server", ownershipStore, locator)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Keep releases the conversation by the exact handback and clears the
// fence, so a successor can adopt it; the history records the hand-over.
func TestKeptConversationPassesToASuccessor(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_keep_owner", "thread-keep")
	if o := ownership(t, s, "thread-keep"); o.State != OwnershipOwned || o.BindingID != b.ID {
		t.Fatalf("enroll did not claim: %+v", o)
	}
	removeWith(t, s, "ctl_keep", b, ConversationKeep)
	// While removing, the binding row still holds the locator and the
	// conversation is fenced: either refusal stops the adoption.
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_keep_early", "thread-keep")); !errors.Is(err, ErrResourceFenced) && !errors.Is(err, ErrIdentity) {
		t.Fatalf("adoption during the removal = %v", err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_keep", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if o := ownership(t, s, "thread-keep"); o.State != OwnershipReleased {
		t.Fatalf("keep = %+v", o)
	}
	successor, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_keep_successor", "thread-keep"))
	if err != nil {
		t.Fatalf("successor = %v", err)
	}
	if o := ownership(t, s, "thread-keep"); o.State != OwnershipOwned || o.BindingID != successor.ID {
		t.Fatalf("successor ownership = %+v", o)
	}
	var history int
	if err := s.db.QueryRow(`SELECT count(*) FROM native_ownership_history WHERE locator='thread-keep'`).Scan(&history); err != nil || history != 3 {
		t.Fatalf("history rows = %d %v", history, err)
	}
}

// A delete holds the conversation in deleting (not adoptable), finishes
// only with an exact proof, which moves the row to deleted in the same
// transaction; a definite no-effect restores the prior state at a fresh
// revision and leaves the revision partial.
func TestDeleteProofAndDefiniteNoEffect(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_delete_owner", "thread-delete")
	removeWith(t, s, "ctl_delete", b, ConversationDelete)
	if o := ownership(t, s, "thread-delete"); o.State != OwnershipDeleting || o.ClaimControlID != "ctl_delete" {
		t.Fatalf("delete claim = %+v", o)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_delete", json.RawMessage(`{}`)); !errors.Is(err, ErrCleanupPending) {
		t.Fatalf("finish before proof = %v", err)
	}
	resource := nativeResource(t, s, "thread-delete")
	attempt, err := s.BeginAttempt(ctx, resource, ActionDelete, "effect")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, attempt.ID, "succeeded", true, json.RawMessage(`{"not_found":true}`)); err != nil {
		t.Fatal(err)
	}
	if o := ownership(t, s, "thread-delete"); o.State != OwnershipDeleted {
		t.Fatalf("after proof = %+v", o)
	}
	control, err := s.FinishRemoval(ctx, "ctl_delete", json.RawMessage(`{}`))
	if err != nil || control.Outcome != "cleaned" {
		t.Fatalf("finish = %+v %v", control, err)
	}

	other := ownedConversation(t, s, "cmd_noeffect_owner", "thread-noeffect")
	before := ownership(t, s, "thread-noeffect")
	removeWith(t, s, "ctl_noeffect", other, ConversationDelete)
	if err := s.RecordDispositionNoEffect(ctx, "ctl_noeffect", 1, nativeResource(t, s, "thread-noeffect"), json.RawMessage(`{"rejected":true}`)); err != nil {
		t.Fatal(err)
	}
	after := ownership(t, s, "thread-noeffect")
	if after.State != OwnershipOwned || after.BindingID != other.ID || after.Revision <= before.Revision+1 {
		t.Fatalf("no-effect restoration = %+v (before %+v)", after, before)
	}
	control, err = s.FinishRemoval(ctx, "ctl_noeffect", json.RawMessage(`{}`))
	if err != nil || control.Outcome != "partial" {
		t.Fatalf("no-effect finish = %+v %v", control, err)
	}
}

// An upgrade after keep is a new revision under the operator's ownership
// revision: a stale one is refused, and a successor that adopted first
// wins. A definite no-effect restores released at a fresh revision, keeps
// the old confirmation stale, and clears the fence unless a D9-closed
// sibling still holds it.
func TestUpgradeAfterKeep(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_upgrade_owner", "thread-upgrade")
	removeWith(t, s, "ctl_upgrade", b, ConversationKeep)
	if _, err := s.FinishRemoval(ctx, "ctl_upgrade", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	released := ownership(t, s, "thread-upgrade")
	if _, _, err := s.AdmitDispositionUpgrade(ctx, "ctl_upgrade", 1, released.Revision-1, ConversationDelete); !errors.Is(err, ErrRevision) {
		t.Fatalf("stale ownership revision = %v", err)
	}
	control, replay, err := s.AdmitDispositionUpgrade(ctx, "ctl_upgrade", 1, released.Revision, ConversationDelete)
	if err != nil || replay || control.Revision != 2 || control.State != "pending" || control.HoldID != "ctl:ctl_upgrade:r2" {
		t.Fatalf("upgrade = %+v %v %v", control, replay, err)
	}
	if _, replay, err := s.AdmitDispositionUpgrade(ctx, "ctl_upgrade", 1, released.Revision, ConversationDelete); err != nil || !replay {
		t.Fatalf("upgrade replay = %v %v", replay, err)
	}
	var first string
	if err := s.db.QueryRow(`SELECT outcome FROM obligation_results WHERE control_id='ctl_upgrade' AND revision=1`).Scan(&first); err != nil || first != "cleaned" {
		t.Fatalf("revision 1 changed: %q %v", first, err)
	}
	if err := s.RecordDispositionNoEffect(ctx, "ctl_upgrade", 2, nativeResource(t, s, "thread-upgrade"), json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	restored := ownership(t, s, "thread-upgrade")
	if restored.State != OwnershipReleased || restored.Revision <= released.Revision {
		t.Fatalf("restored = %+v", restored)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_upgrade", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitDispositionUpgrade(ctx, "ctl_upgrade", 2, released.Revision, ConversationDelete); !errors.Is(err, ErrRevision) {
		t.Fatalf("the pre-claim confirmation became current again: %v", err)
	}
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_upgrade_successor", "thread-upgrade")); err != nil {
		t.Fatalf("successor after no-effect = %v", err)
	}
}

// A D9-closed link on the conversation keeps its fence through every
// clearing path: the successor stays refused after keep.
func TestD9ClosedSiblingKeepsTheFence(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_d9_owner", "thread-d9")
	removeWith(t, s, "ctl_d9_keep", b, ConversationKeep)
	cleanupControl(t, s, "ctl_d9_sibling")
	sibling, err := s.LinkResource(ctx, "ctl_d9_sibling", 1, ResourceNativeSession, NativeSessionIdentity("codex-app-server", ownershipStore, "thread-d9"), ActionRetain)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseUnresolved(ctx, "ctl_d9_sibling", 1, sibling, CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_d9_keep", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if o := ownership(t, s, "thread-d9"); o.State != OwnershipReleased {
		t.Fatalf("keep = %+v", o)
	}
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_d9_successor", "thread-d9")); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("successor over a D9 fence = %v", err)
	}
}

// Until a disposition is verified, a requested delete keeps the
// conversation: no claim, a retain link, and the refusal named.
func TestUnverifiedDispositionKeepsTheConversation(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := ownedConversation(t, s, "cmd_unverified_owner", "thread-unverified")
	if refusal := s.DispositionRefusal(b, ConversationDelete); refusal != "native_delete_unsupported" {
		t.Fatalf("refusal = %q", refusal)
	}
	removeWith(t, s, "ctl_unverified", b, ConversationDelete)
	if o := ownership(t, s, "thread-unverified"); o.State != OwnershipOwned || o.ClaimControlID != "" {
		t.Fatalf("an unverified delete claimed the conversation: %+v", o)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_unverified", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if o := ownership(t, s, "thread-unverified"); o.State != OwnershipReleased {
		t.Fatalf("kept = %+v", o)
	}
}

// A sibling obligation that kept a released conversation fenced re-evaluates
// adoptability when it finishes.
func TestFinishingABlockingSiblingMakesTheConversationAdoptable(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_sibling_owner", "thread-sibling")
	removeWith(t, s, "ctl_sibling_keep", b, ConversationKeep)
	cleanupControl(t, s, "ctl_sibling_blocker")
	// The blocker waits on another action, so the keep's retain proof does
	// not also satisfy it.
	if _, err := s.LinkResource(ctx, "ctl_sibling_blocker", 1, ResourceNativeSession, NativeSessionIdentity("codex-app-server", ownershipStore, "thread-sibling"), ActionArchive); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_sibling_keep", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_sibling_early", "thread-sibling")); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("adoption while the sibling waits = %v", err)
	}
	resource := nativeResource(t, s, "thread-sibling")
	attempt, err := s.BeginAttempt(ctx, resource, ActionArchive, "observation")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, attempt.ID, "succeeded", true, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinalizeObligation(ctx, "ctl_sibling_blocker", 1, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_sibling_successor", "thread-sibling")); err != nil {
		t.Fatalf("successor after the blocker finished = %v", err)
	}
}

// A late conversation covered by an open removal is linked to it as kept;
// the removal finishes with it retained and still fenced, and a requested
// delete is reported refused (no ownership was established). A removal
// already final is never rewritten.
func TestLateNativeHandleIsKeptFencedByItsOpenRemoval(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	request := spawn("cmd_late_kept")
	request.ProfileSnapshot = scopedEnroll("unused", "unused").ProfileSnapshot
	b, _, _, err := s.CreateSpawn(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	removeWith(t, s, "ctl_late_kept", b, ConversationDelete)
	if err := s.SetNativeIdentity(ctx, request.CommandID, "codex", "thread-late-kept"); !errors.Is(err, ErrCutOff) {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, request.CommandID, "outcome_unknown", Patch{FailureCode: "cut_off", FailureSummary: "cut off"}); err != nil {
		t.Fatal(err)
	}
	control, err := s.FinishRemoval(ctx, "ctl_late_kept", json.RawMessage(`{"deletion":"unsupported"}`))
	if err != nil || control.Outcome != "partial" {
		t.Fatalf("finish = %+v %v", control, err)
	}
	requested, action, disposition, err := s.ConversationDisposition(ctx, "ctl_late_kept", 1)
	if err != nil || requested != ConversationDelete || action != ActionRetain || disposition != "satisfied" {
		t.Fatalf("late item = %s %s %s %v", requested, action, disposition, err)
	}
	identity := NativeSessionIdentity("codex-app-server", ownershipStore, "thread-late-kept")
	if fenced, err := s.ResourceFenced(ctx, ResourceNativeSession, identity); err != nil || !fenced {
		t.Fatalf("late handle unfenced: %v %v", fenced, err)
	}
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_late_adopter", "thread-late-kept")); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("adopted a late handle: %v", err)
	}
}

// A partial keep with a D9-closed old worker never hands the conversation
// back: a finish replay, an upgrade and a later fence re-evaluation all leave
// it owned by the removed binding and fenced.
func TestPartialKeepStaysFencedThroughReplayUpgradeAndReevaluation(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_partial_keep", "thread-partial-keep")
	removeWith(t, s, "ctl_partial_keep", b, ConversationKeep)
	worker, err := s.LinkResource(ctx, "ctl_partial_keep", 1, ResourceProcess, "old-worker", ActionStop)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseUnresolved(ctx, "ctl_partial_keep", 1, worker, CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_partial_keep", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_partial_keep", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("finish replay = %v", err)
	}
	o := ownership(t, s, "thread-partial-keep")
	if o.State != OwnershipOwned || o.BindingID != b.ID {
		t.Fatalf("partial keep released the conversation: %+v", o)
	}
	if _, _, err := s.AdmitDispositionUpgrade(ctx, "ctl_partial_keep", 1, o.Revision, ConversationDelete); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("upgrade of an unreleased conversation = %v", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reevaluateRevisionFencesTx(ctx, tx, "ctl_partial_keep", 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_partial_successor", "thread-partial-keep")); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("successor after re-evaluation = %v", err)
	}
}

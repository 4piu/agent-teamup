package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reserveOwner(t *testing.T, state *Store, command string) (Binding, ControlClaim, ControlOwner) {
	t.Helper()
	binding, journal, replay, err := state.CreateEnroll(context.Background(), enroll(command, "exact-owner-conversation"))
	if err != nil || replay {
		t.Fatalf("reserve: %+v err=%v", binding, err)
	}
	claim := ControlClaim{EffectEpoch: 1, CommandID: command, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: "Exact worker", BindingID: binding.ID, AcquisitionID: AcquisitionID(journal)}
	owner := ControlOwner{ControlMode: "managed", ServiceID: "svc_exact", EnablementRevision: 2, BindingID: binding.ID, AcquisitionID: claim.AcquisitionID, Revision: 1}
	return binding, claim, owner
}

func TestControlOwnerPrivateStatePersistsExactClaimAndCapturedRelease(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "state.sqlite3")
	state, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	binding, claim, owner := reserveOwner(t, state, "cmd_owner_durable")
	if claim.AcquisitionID != "cmd_owner_durable/1" {
		t.Fatalf("correlation=%s", claim.AcquisitionID)
	}
	prepared, err := state.PrepareControlClaim(ctx, claim)
	if err != nil || prepared.PendingControlClaim == nil || *prepared.PendingControlClaim != claim || prepared.Revision != binding.Revision {
		t.Fatalf("prepare: %+v err=%v", prepared, err)
	}
	changed := claim
	changed.DisplayName = "Different immutable body"
	if _, err := state.PrepareControlClaim(ctx, changed); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("changed replay accepted: %v", err)
	}
	if err := state.MarkControlClaimNativeExited(ctx, binding.ID, claim.AcquisitionID); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	state, err = Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	read, err := state.Get(ctx, binding.ID)
	if err != nil || read.PendingControlClaim == nil || !read.PendingControlClaim.NativeExited || read.PendingControlClaim.ExpectedRevision != 0 || read.PendingControlClaim.AcquisitionID != claim.AcquisitionID {
		t.Fatalf("lost pending proof: %+v err=%v", read, err)
	}
	read, err = state.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, "member-exact", owner)
	if err != nil || read.PendingControlClaim != nil || read.ControlOwner == nil || *read.ControlOwner != owner || read.MemberID != "member-exact" || read.AttachmentState == "online" {
		t.Fatalf("claim confused with logical attach: %+v err=%v", read, err)
	}
	release := ControlRelease{MemberID: read.MemberID, Owner: owner}
	if err := state.PrepareControlRelease(ctx, release); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	state, err = Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	read, err = state.Get(ctx, binding.ID)
	if err != nil || read.PendingOwnerRelease == nil || *read.PendingOwnerRelease != release {
		t.Fatalf("captured handback lost: %+v err=%v", read, err)
	}
	if err := state.ConfirmControlRelease(ctx, release); err != nil {
		t.Fatal(err)
	}
	read, err = state.Get(ctx, binding.ID)
	if err != nil || read.PendingOwnerRelease != nil || read.ControlOwner == nil || read.ControlOwner.ControlMode != "byoc" || read.ControlOwner.Revision != owner.Revision {
		t.Fatalf("released tuple erased: %+v err=%v", read, err)
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"session_handle", "managed_context", "fixture-service-session"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("credential/context persisted: %s", encoded)
		}
	}
}

func TestClaimedMemberStillNeedsExactAttachmentEvidence(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	binding, claim, owner := reserveOwner(t, state, "cmd_owner_attachment")
	if _, err := state.PrepareControlClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if _, err := state.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, "member-exact", owner); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, claim.CommandID, "succeeded", Patch{}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("claim proved online: %v", err)
	}
	if err := state.RecordMemberEvidence(ctx, claim.CommandID, "member-exact"); !errors.Is(err, ErrPhase) {
		t.Fatalf("attachment outside onboarding: %v", err)
	}
	if err := state.Advance(ctx, claim.CommandID, "reserved", "onboarding_requested"); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordMemberEvidence(ctx, claim.CommandID, "member-wrong"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("different member accepted: %v", err)
	}
	if err := state.RecordMemberEvidence(ctx, claim.CommandID, "member-exact"); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordMemberEvidence(ctx, claim.CommandID, "member-exact"); err != nil {
		t.Fatal(err)
	}
	read, err := state.Get(ctx, binding.ID)
	journal, found, journalErr := state.Journal(ctx, claim.CommandID)
	if err != nil || journalErr != nil || !found || read.AttachmentState != "online" || journal.Phase != "attachment_observed" || read.ControlOwner == nil || *read.ControlOwner != owner {
		t.Fatalf("exact evidence not recorded: %+v %+v err=%v %v", read, journal, err, journalErr)
	}
}

func TestOldCapturedReleaseCannotMutateNewAcquisition(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	binding, claim, owner := reserveOwner(t, state, "cmd_old_owner")
	if _, err := state.PrepareControlClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if _, err := state.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, "member-exact", owner); err != nil {
		t.Fatal(err)
	}
	old := ControlRelease{MemberID: "member-exact", Owner: owner}
	if err := state.PrepareControlRelease(ctx, old); err != nil {
		t.Fatal(err)
	}
	newer := owner
	newer.AcquisitionID = "cmd_new_owner/19"
	newer.Revision++
	encoded, err := json.Marshal(newer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET control_owner=? WHERE id=?`, encoded, binding.ID); err != nil {
		t.Fatal(err)
	}
	if err := state.ConfirmControlRelease(ctx, old); !errors.Is(err, ErrRevision) {
		t.Fatalf("old release mutated newer owner: %v", err)
	}
	if err := state.PrepareControlRelease(ctx, old); !errors.Is(err, ErrRevision) {
		t.Fatalf("old callback prepared new release: %v", err)
	}
	read, err := state.Get(ctx, binding.ID)
	if err != nil || read.ControlOwner == nil || *read.ControlOwner != newer || read.PendingOwnerRelease == nil || *read.PendingOwnerRelease != old {
		t.Fatalf("stale callback changed tuples: %+v err=%v", read, err)
	}
}

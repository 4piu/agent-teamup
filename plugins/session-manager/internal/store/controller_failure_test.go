package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func readyCleanupFailureBinding(t *testing.T, state *Store, command string) (Binding, string) {
	t.Helper()
	ctx := context.Background()
	binding, claim, owner := reserveOwner(t, state, command)
	if err := state.RecordNativeProcess(ctx, binding.ID, command, nativeIdentity(42)); err != nil {
		t.Fatal(err)
	}
	if _, err := state.PrepareControlClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if _, err := state.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, "member-cleanup", owner); err != nil {
		t.Fatal(err)
	}
	if err := state.Advance(ctx, command, "reserved", "onboarding_requested"); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordMemberEvidence(ctx, command, "member-cleanup"); err != nil {
		t.Fatal(err)
	}
	stamp := "2026-10-04T12:00:00Z"
	binding, err := state.Complete(ctx, command, "succeeded", Patch{EffectiveSettings: &Settings{ObservedAt: &stamp}})
	if err != nil {
		t.Fatal(err)
	}
	// Nonzero recovery intent must survive a failed cleanup too.
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET desired_running=1,desired_source_acquisition_id=?,service_id='svc_cleanup',enablement_revision=3,intentional_stop_count=2,recovery_attempt_consumed=1 WHERE id=?`, claim.AcquisitionID, binding.ID); err != nil {
		t.Fatal(err)
	}
	binding, err = state.Get(ctx, binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	return binding, claim.AcquisitionID
}

func TestControllerCleanupFailurePreservesIdentityOwnershipIntentAndReceipts(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	before, acquisition := readyCleanupFailureBinding(t, state, "cmd_cleanup_failure")
	process, _, _ := state.NativeProcess(ctx, before.ID)
	journal, _, _ := state.Journal(ctx, before.OriginCommandID)
	const summary = "owned process group still exists; control is unavailable"
	after, err := state.RecordControllerCleanupFailure(ctx, before.ID, before.Revision, acquisition, summary)
	if err != nil || after.Revision != before.Revision+1 || after.LastFailure == nil || after.LastFailure.Code != "controller_cleanup_unconfirmed" || after.LastFailure.Summary != summary {
		t.Fatalf("failure transition: %+v err=%v", after, err)
	}
	if after.LastFailureAt == nil || after.AvailabilityObservedAt == nil || !after.LastFailureAt.Equal(after.UpdatedAt) || !after.AvailabilityObservedAt.Equal(after.UpdatedAt) {
		t.Fatal("failure observation timestamps are inconsistent")
	}
	want := before
	want.ControllerState, want.TurnState, want.AttachmentState, want.AvailabilityCode = "unknown", "unknown", "unknown", "unknown"
	want.AvailabilitySummary, want.Revision = summary, before.Revision+1
	want.UpdatedAt, want.AvailabilityObservedAt, want.LastFailureAt, want.LastFailure = after.UpdatedAt, after.AvailabilityObservedAt, after.LastFailureAt, after.LastFailure
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("failure changed unrelated durable facts: got=%+v want=%+v", after, want)
	}
	assertNativeProcess(t, state, process)
	if got, _, err := state.Journal(ctx, before.OriginCommandID); err != nil || !reflect.DeepEqual(got, journal) {
		t.Fatalf("cleanup rewrote original command receipt: %+v err=%v", got, err)
	}
	if replay, err := state.RecordControllerCleanupFailure(ctx, after.ID, after.Revision, acquisition, summary); err != nil || !reflect.DeepEqual(replay, after) {
		t.Fatalf("duplicate failure changed revision: %+v err=%v", replay, err)
	}
}

func TestControllerCleanupFailureFencesAcquisitionRevisionAndReservation(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	binding, acquisition := readyCleanupFailureBinding(t, state, "cmd_cleanup_fences")
	for _, test := range []struct {
		name, acquisition string
		revision          int64
		want              error
	}{
		{"stale acquisition", "cmd_stale/1", binding.Revision, ErrCommandConflict},
		{"missing acquisition", "", binding.Revision, ErrCommandConflict},
		{"stale revision", acquisition, binding.Revision - 1, ErrRevision},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := state.RecordControllerCleanupFailure(ctx, binding.ID, test.revision, test.acquisition, "cleanup unconfirmed"); !errors.Is(err, test.want) {
				t.Fatalf("error=%v want=%v", err, test.want)
			}
			assertBindingUnchanged(t, state, binding)
		})
	}
	reserved, journal, _, err := state.Reserve(ctx, MutationRequest{CommandID: "cmd_cleanup_reserved", InputDigest: digest("cleanup-reserved"), BindingID: binding.ID, Operation: "controller.release", ExpectedRevision: binding.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.RecordControllerCleanupFailure(ctx, binding.ID, reserved.Revision, acquisition, "cleanup unconfirmed"); !errors.Is(err, ErrReserved) {
		t.Fatalf("active command was overwritten: %v", err)
	}
	assertBindingUnchanged(t, state, reserved)
	completed, err := state.Complete(ctx, journal.CommandID, "failed", Patch{FailureCode: "release_unconfirmed", FailureSummary: "release could not verify exit"})
	if err != nil {
		t.Fatal(err)
	}
	if after, err := state.RecordControllerCleanupFailure(ctx, binding.ID, completed.Revision, acquisition, "cleanup unconfirmed"); err != nil || after.ControllerState != "unknown" {
		t.Fatalf("failure after reserved command: %+v err=%v", after, err)
	}
}

func TestControllerCleanupFailureDoesNotInferAbsenceFromMissingProcessRecord(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	binding := managed(t, state, "cmd_cleanup_no_process")
	after, err := state.RecordControllerCleanupFailure(ctx, binding.ID, binding.Revision, "", "live retained controller cleanup failed")
	if err != nil || after.ControllerState != "unknown" || after.TurnState != "unknown" || after.NativeLocator != binding.NativeLocator {
		t.Fatalf("missing record fabricated absence: %+v err=%v", after, err)
	}
	if _, found, err := state.NativeProcess(ctx, binding.ID); err != nil || found {
		t.Fatalf("cleanup invented process evidence: found=%t err=%v", found, err)
	}
}

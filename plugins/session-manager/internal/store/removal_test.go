package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

var keepOptions = json.RawMessage(`{"delete_native_session":false}`)

// Admission is the first boundary: the binding leaves managed, automatic
// recovery stops wanting it, and no ordinary operation is admitted.
func TestAdmitRemovalFencesTheBindingAndReplays(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_remove_admit")
	control, replay, err := s.AdmitRemoval(ctx, "ctl_admit", b.ID, "dismissal", keepOptions, nil)
	if err != nil || replay || control.State != "pending" || control.CoreRetired {
		t.Fatalf("admit = %+v replay=%v err=%v", control, replay, err)
	}
	fenced, err := s.Get(ctx, b.ID)
	if err != nil || fenced.BindingState != "removing" || fenced.DesiredRunning || fenced.Revision <= b.Revision {
		t.Fatalf("fenced binding = %+v, %v", fenced, err)
	}
	if _, _, _, err := s.Reserve(ctx, MutationRequest{CommandID: "cmd_after_fence", InputDigest: digest("after"), BindingID: b.ID, Operation: "controller.release", ExpectedRevision: fenced.Revision}); !errors.Is(err, ErrWorkerRemoving) {
		t.Fatalf("ordinary operation after the fence: %v", err)
	}
	if again, replay, err := s.AdmitRemoval(ctx, "ctl_admit", b.ID, "dismissal", keepOptions, nil); err != nil || !replay || again.ControlID != control.ControlID {
		t.Fatalf("replay = %+v %v %v", again, replay, err)
	}
	if _, _, err := s.AdmitRemoval(ctx, "ctl_admit", b.ID, "operator", keepOptions, nil); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("conflicting replay: %v", err)
	}
	if after, _ := s.Get(ctx, b.ID); after.Revision != fenced.Revision {
		t.Fatal("a replay advanced the binding again")
	}
}

// An operation admitted before the cutoff can no longer succeed: its success
// is refused (ErrCutOff), it can still end with an unknown outcome, and it
// never makes the binding managed or wanted again.
func TestCompletionAfterRemovalKeepsTheFence(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, _, _, err := s.CreateSpawn(ctx, spawn("cmd_remove_inflight"))
	if err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, s, "cmd_remove_inflight")
	if err := s.SetNativeIdentity(ctx, "cmd_remove_inflight", "codex", "thread-inflight"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitRemoval(ctx, "ctl_inflight", b.ID, "dismissal", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	member := "member-inflight"
	if _, err := s.Complete(ctx, "cmd_remove_inflight", "succeeded", Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)}); !errors.Is(err, ErrCutOff) {
		t.Fatalf("success after the cutoff = %v", err)
	}
	completed, err := s.Complete(ctx, "cmd_remove_inflight", "outcome_unknown", Patch{FailureCode: "cut_off", FailureSummary: "a removal cut the operation off"})
	if err != nil {
		t.Fatal(err)
	}
	if completed.BindingState != "removing" || completed.DesiredRunning {
		t.Fatalf("completion revived the binding: %+v", completed)
	}
	journal, _, err := s.Journal(ctx, "cmd_remove_inflight")
	if err != nil || journal.Terminal != "outcome_unknown" {
		t.Fatalf("the cut-off operation's outcome = %+v, %v", journal, err)
	}
	if candidates, err := s.ListRecoveryCandidates(ctx); err != nil || len(candidates) != 0 {
		t.Fatalf("a removing binding is a recovery candidate: %+v, %v", candidates, err)
	}
}

// Proof needs the core-side fence and no operation in flight; it removes and
// tombstones the binding, after which registration is refused.
func TestFinishRemovalNeedsBothFencesAndTombstones(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_remove_finish")
	if _, _, err := s.AdmitRemoval(ctx, "ctl_finish", b.ID, "operator", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	result := json.RawMessage(`{"controller_process":"proved","native_session":"retained","deletion":"not_requested","creators":{"resolved":0}}`)
	if _, err := s.FinishRemoval(ctx, "ctl_finish", result); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("proof before the core fence: %v", err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_finish"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_finish"); err != nil {
		t.Fatalf("core retirement is not idempotent: %v", err)
	}
	if err := s.MarkControlReported(ctx, "ctl_finish"); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("reported before proof: %v", err)
	}
	proved, err := s.FinishRemoval(ctx, "ctl_finish", result)
	if err != nil || proved.State != "final" || proved.Outcome != "cleaned" || !jsonEquivalent(proved.Result, result) {
		t.Fatalf("finish = %+v, %v", proved, err)
	}
	if again, err := s.FinishRemoval(ctx, "ctl_finish", result); err != nil || again.State != "final" {
		t.Fatalf("identical proof is not idempotent: %+v, %v", again, err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_finish", json.RawMessage(`{"controller_process":"pending"}`)); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("a different result replaced the proof: %v", err)
	}
	removed, err := s.Get(ctx, b.ID)
	if err != nil || removed.BindingState != "removed" {
		t.Fatalf("binding after proof = %+v, %v", removed, err)
	}
	if tombstoned, err := s.BindingTombstoned(ctx, b.ID); err != nil || !tombstoned {
		t.Fatalf("tombstone = %v, %v", tombstoned, err)
	}
	if err := s.RecordBindingRegistration(ctx, b.ID, "spawn", "", 0); !errors.Is(err, ErrWorkerRemoving) {
		t.Fatalf("registration of a removed binding: %v", err)
	}
	if err := s.MarkControlReported(ctx, "ctl_finish"); err != nil {
		t.Fatal(err)
	}
	// A reported control stays open until its hold release is acknowledged.
	if open, err := s.OpenBindingControls(ctx); err != nil || len(open) != 1 || open[0].State != "reported" {
		t.Fatalf("open controls after report = %+v, %v", open, err)
	}
	if err := s.MarkControlReleased(ctx, "ctl_finish"); err != nil {
		t.Fatal(err)
	}
	if open, err := s.OpenBindingControls(ctx); err != nil || len(open) != 0 {
		t.Fatalf("open controls after release = %+v, %v", open, err)
	}
}

// Proof waits for an operation still in flight.
func TestFinishRemovalWaitsForAnInFlightOperation(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, _, _, err := s.CreateSpawn(ctx, spawn("cmd_remove_wait"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitRemoval(ctx, "ctl_wait", b.ID, "dismissal", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_wait"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_wait", json.RawMessage(`{}`)); !errors.Is(err, ErrReserved) {
		t.Fatalf("proof with an operation in flight: %v", err)
	}
}

// A control can name a binding this store never finished creating.
func TestRemovalOfAnUnknownBinding(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	if _, _, err := s.AdmitRemoval(ctx, "ctl_unknown", "bnd_unknown", "dismissal", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_unknown", json.RawMessage(`{"controller_process":"proved"}`)); err != nil {
		t.Fatal(err)
	}
	if tombstoned, _ := s.BindingTombstoned(ctx, "bnd_unknown"); !tombstoned {
		t.Fatal("unknown binding was not tombstoned")
	}
}

// Removal admission is the creator cutoff: no new launch or inspection is
// admitted while removing or after removal.
func TestRemovalRefusesNewLaunches(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_cutoff")
	if _, _, err := s.AdmitRemoval(ctx, "ctl_cutoff", b.ID, "operator", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginWorkerLaunch(ctx, b.ID, "cmd_cutoff", "inspection"); !errors.Is(err, ErrWorkerRemoving) {
		t.Fatalf("launch while removing = %v", err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_cutoff"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_cutoff", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginWorkerLaunch(ctx, b.ID, "cmd_cutoff", "inspection"); !errors.Is(err, ErrWorkerRemoving) {
		t.Fatalf("launch after removal = %v", err)
	}
}

// FinishRemoval rechecks creators in its own transaction, so a creator the
// proof's snapshot missed blocks it. The late creator is inserted directly,
// because the admission cutoff refuses it through the API.
func TestFinishRemovalRefusesAnOpenCreator(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_late_creator")
	if _, _, err := s.AdmitRemoval(ctx, "ctl_late_creator", b.ID, "operator", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_late_creator"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO worker_launch_attempts(attempt_id,binding_id,command_id,purpose,owner_nonce,state,started_at) VALUES('wla_late',?,'cmd_late_creator','inspection',printf('%064d',0),'attempted','2026-10-11T00:00:00Z')`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_late_creator", []byte(`{}`)); !errors.Is(err, ErrReserved) {
		t.Fatalf("finish with an open creator = %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE worker_launch_attempts SET state='closed',no_process_started=1 WHERE attempt_id='wla_late'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_late_creator", []byte(`{}`)); err != nil {
		t.Fatalf("finish after the creator closed = %v", err)
	}
}

// A pending reason is recorded, kept when unchanged, shown, and cleared by
// the proof.
func TestRemovalPendingReason(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_reason")
	if _, _, err := s.AdmitRemoval(ctx, "ctl_reason", b.ID, "operator", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRemovalPending(ctx, "ctl_reason", "waiting for the controller"); err != nil {
		t.Fatal(err)
	}
	view, err := s.BindingRemoval(ctx, b.ID)
	if err != nil || view.Controls[0].PendingReason == nil || *view.Controls[0].PendingReason != "waiting for the controller" {
		t.Fatalf("view = %+v, %v", view, err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_reason"); err != nil {
		t.Fatal(err)
	}
	control, err := s.FinishRemoval(ctx, "ctl_reason", []byte(`{}`))
	if err != nil || control.PendingReason != "" {
		t.Fatalf("proved control = %+v, %v", control, err)
	}
}

// An operator admission compares the expected revision in its own
// transaction; a stale one admits nothing, and an exact replay comes first.
func TestOperatorAdmissionComparesRevision(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_revision")
	stale := b.Revision - 1
	if _, _, err := s.AdmitRemoval(ctx, "ctl_revision", b.ID, "operator", keepOptions, &stale); !errors.Is(err, ErrRevision) {
		t.Fatalf("stale admission = %v", err)
	}
	if _, found, err := s.BindingControl(ctx, "ctl_revision"); err != nil || found {
		t.Fatalf("stale admission recorded a control: %v %v", found, err)
	}
	if current, err := s.Get(ctx, b.ID); err != nil || current.BindingState != b.BindingState || current.Revision != b.Revision {
		t.Fatalf("stale admission changed the binding: %+v %v", current, err)
	}
	expected := b.Revision
	if _, replayed, err := s.AdmitRemoval(ctx, "ctl_revision", b.ID, "operator", keepOptions, &expected); err != nil || replayed {
		t.Fatalf("admission = %v %v", replayed, err)
	}
	// The fence moved the revision; the same control still replays.
	if _, replayed, err := s.AdmitRemoval(ctx, "ctl_revision", b.ID, "operator", keepOptions, &expected); err != nil || !replayed {
		t.Fatalf("replay = %v %v", replayed, err)
	}
}

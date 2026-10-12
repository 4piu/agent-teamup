package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func cleanupControl(t *testing.T, s *Store, controlID string) {
	t.Helper()
	if _, _, err := s.AdmitRemoval(context.Background(), controlID, "bnd_"+controlID, "dismissal", json.RawMessage(`{"delete_native_session":false}`), nil); err != nil {
		t.Fatal(err)
	}
}

func linkDisposition(t *testing.T, s *Store, controlID, resourceID string) string {
	t.Helper()
	links, err := s.ObligationLinks(context.Background(), controlID, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.ResourceID == resourceID {
			return link.Disposition
		}
	}
	t.Fatalf("no link from %s to %s", controlID, resourceID)
	return ""
}

var evidence = json.RawMessage(`{"proof":"test"}`)

// Two obligations share one resource: one effect at a time, and one proof of
// the action satisfies both links.
func TestCleanupSharedResourceOneEffectBothSatisfied(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_cancel")
	cleanupControl(t, s, "ctl_remove")
	process, err := s.LinkResource(ctx, "ctl_cancel", 1, ResourceProcess, "pid:42@boot", ActionStop)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.LinkResource(ctx, "ctl_remove", 1, ResourceProcess, "pid:42@boot", ActionStop)
	if err != nil || again != process {
		t.Fatalf("shared identity made a second resource: %s %s %v", process, again, err)
	}
	attempt, err := s.BeginAttempt(ctx, process, ActionStop, "effect")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginAttempt(ctx, process, ActionStop, "effect"); !errors.Is(err, ErrEffectReserved) {
		t.Fatalf("a second concurrent effect = %v", err)
	}
	if err := s.FinishAttempt(ctx, attempt.ID, "succeeded", true, evidence); err != nil {
		t.Fatal(err)
	}
	for _, control := range []string{"ctl_cancel", "ctl_remove"} {
		if got := linkDisposition(t, s, control, process); got != "satisfied" {
			t.Fatalf("%s link = %s", control, got)
		}
		if outcome, err := s.FinalizeObligation(ctx, control, 1, json.RawMessage(`{}`)); err != nil || outcome != "cleaned" {
			t.Fatalf("%s finalize = %s %v", control, outcome, err)
		}
	}
}

// An uncertain effect stays reserved: only observation may follow, and an
// observation's proof settles it.
func TestCleanupUncertainEffectAllowsOnlyObservation(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_delete")
	session, err := s.LinkResource(ctx, "ctl_delete", 1, ResourceNativeSession, "opencode|store|ses_1", ActionDelete)
	if err != nil {
		t.Fatal(err)
	}
	effect, err := s.BeginAttempt(ctx, session, ActionDelete, "effect")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, effect.ID, "uncertain", false, evidence); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginAttempt(ctx, session, ActionDelete, "effect"); !errors.Is(err, ErrEffectReserved) {
		t.Fatalf("a second delete after an uncertain one = %v", err)
	}
	observation, err := s.BeginAttempt(ctx, session, ActionDelete, "observation")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, observation.ID, "succeeded", true, evidence); err != nil {
		t.Fatal(err)
	}
	if got := linkDisposition(t, s, "ctl_delete", session); got != "satisfied" {
		t.Fatalf("link = %s", got)
	}
	if _, err := s.BeginAttempt(ctx, session, ActionDelete, "effect"); err != nil {
		t.Fatalf("the proof did not settle the uncertain effect: %v", err)
	}
	if err := s.FinishAttempt(ctx, effect.ID, "succeeded", false, evidence); !errors.Is(err, ErrPhase) {
		t.Fatalf("a settled attempt was finished again: %v", err)
	}
}

// Archive is reversible: a proof older than the link never satisfies it,
// whatever the clock says; a stop proof (irreversible) does.
func TestCleanupProofFreshnessUsesSequenceNotClock(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_first")
	cleanupControl(t, s, "ctl_second")
	thread, err := s.LinkResource(ctx, "ctl_first", 1, ResourceNativeSession, "codex|thread_1", ActionArchive)
	if err != nil {
		t.Fatal(err)
	}
	observation, err := s.BeginAttempt(ctx, thread, ActionArchive, "observation")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, observation.ID, "succeeded", true, evidence); err != nil {
		t.Fatal(err)
	}
	if got := linkDisposition(t, s, "ctl_first", thread); got != "satisfied" {
		t.Fatalf("first archive link = %s", got)
	}
	// Equal wall clocks cannot help an old proof: the order is the sequence.
	if _, err := s.db.Exec(`UPDATE resource_proofs SET observed_at='9999-12-31T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LinkResource(ctx, "ctl_second", 1, ResourceNativeSession, "codex|thread_1", ActionArchive); err != nil {
		t.Fatal(err)
	}
	if got := linkDisposition(t, s, "ctl_second", thread); got != "pending" {
		t.Fatalf("an old archive proof satisfied a newer link: %s", got)
	}
	fresh, err := s.BeginAttempt(ctx, thread, ActionArchive, "observation")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, fresh.ID, "succeeded", true, evidence); err != nil {
		t.Fatal(err)
	}
	if got := linkDisposition(t, s, "ctl_second", thread); got != "satisfied" {
		t.Fatalf("a fresh archive proof did not satisfy the link: %s", got)
	}
	// A stop proved before a link is still proof.
	process, _ := s.LinkResource(ctx, "ctl_first", 1, ResourceProcess, "pid:7@boot", ActionStop)
	stop, _ := s.BeginAttempt(ctx, process, ActionStop, "effect")
	if err := s.FinishAttempt(ctx, stop.ID, "succeeded", true, evidence); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LinkResource(ctx, "ctl_second", 1, ResourceProcess, "pid:7@boot", ActionStop); err != nil {
		t.Fatal(err)
	}
	if got := linkDisposition(t, s, "ctl_second", process); got != "satisfied" {
		t.Fatalf("an earlier stop proof did not satisfy a later stop link: %s", got)
	}
	// One revision links a resource for one action: another action on it is a
	// conflict, not silently ignored (an upgrade is a new revision).
	if _, err := s.LinkResource(ctx, "ctl_second", 1, ResourceNativeSession, "codex|thread_1", ActionDelete); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("a second action on one link = %v", err)
	}
}

// D9: closing one obligation's link leaves a sibling obligation waiting; the
// closed obligation finalizes partial; the fence stays; replay is stable and
// a stale revision or a wrong confirmation is refused.
func TestCleanupCloseUnresolvedIsLinkLocal(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_abandon")
	cleanupControl(t, s, "ctl_dismiss")
	creator, err := s.LinkResource(ctx, "ctl_abandon", 1, ResourceCapturedCreator, "cmd_hung", ActionSettle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LinkResource(ctx, "ctl_dismiss", 1, ResourceCapturedCreator, "cmd_hung", ActionSettle); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinalizeObligation(ctx, "ctl_abandon", 1, json.RawMessage(`{}`)); !errors.Is(err, ErrCleanupPending) {
		t.Fatalf("finalize with a pending link = %v", err)
	}
	if err := s.CloseUnresolved(ctx, "ctl_abandon", 1, creator, "yes"); err == nil {
		t.Fatal("a close without the exact confirmation was accepted")
	}
	if err := s.CloseUnresolved(ctx, "ctl_abandon", 2, creator, CloseUnresolvedConfirmation); !errors.Is(err, ErrRevision) {
		t.Fatalf("a stale revision close = %v", err)
	}
	for range 2 {
		if err := s.CloseUnresolved(ctx, "ctl_abandon", 1, creator, CloseUnresolvedConfirmation); err != nil {
			t.Fatalf("close (and its replay) = %v", err)
		}
	}
	if got := linkDisposition(t, s, "ctl_dismiss", creator); got != "pending" {
		t.Fatalf("closing one obligation changed its sibling: %s", got)
	}
	if outcome, err := s.FinalizeObligation(ctx, "ctl_abandon", 1, json.RawMessage(`{}`)); err != nil || outcome != "partial" {
		t.Fatalf("closed obligation finalize = %s %v", outcome, err)
	}
	if _, err := s.FinalizeObligation(ctx, "ctl_dismiss", 1, json.RawMessage(`{}`)); !errors.Is(err, ErrCleanupPending) {
		t.Fatalf("sibling finalized without proof: %v", err)
	}
	if fenced, err := s.ResourceFenced(ctx, ResourceCapturedCreator, "cmd_hung"); err != nil || !fenced {
		t.Fatalf("closed resource lost its fence: %v %v", fenced, err)
	}
	control, _, err := s.BindingControl(ctx, "ctl_abandon")
	if err != nil || control.State != "final" || control.Outcome != "partial" {
		t.Fatalf("closed control = %+v %v", control, err)
	}
}

// A handle from a cut-off command joins every open obligation covering that
// command; once they are all final it is still recorded, fenced, as late
// evidence, and no final result changes.
func TestCleanupLateCreator(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_open")
	if _, err := s.LinkResource(ctx, "ctl_open", 1, ResourceCapturedCreator, "cmd_spawn", ActionSettle); err != nil {
		t.Fatal(err)
	}
	late, err := s.RegisterLateCreator(ctx, "cmd_spawn", ResourceProcess, "pid:99@boot", ActionStop, evidence)
	if err != nil || late.Recorded || len(late.CoveringControls) != 1 || late.CoveringControls[0] != "ctl_open" {
		t.Fatalf("late creator = %+v %v", late, err)
	}
	if got := linkDisposition(t, s, "ctl_open", late.ResourceID); got != "pending" {
		t.Fatalf("late handle link = %s", got)
	}
	links, _ := s.ObligationLinks(ctx, "ctl_open", 1)
	for _, link := range links {
		if err := s.CloseUnresolved(ctx, "ctl_open", 1, link.ResourceID, CloseUnresolvedConfirmation); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.FinalizeObligation(ctx, "ctl_open", 1, json.RawMessage(`{"final":true}`)); err != nil {
		t.Fatal(err)
	}
	after, err := s.RegisterLateCreator(ctx, "cmd_spawn", ResourceProcess, "pid:100@boot", ActionStop, evidence)
	if err != nil || !after.Recorded || len(after.CoveringControls) != 0 {
		t.Fatalf("late creator after final = %+v %v", after, err)
	}
	if fenced, _ := s.ResourceFenced(ctx, ResourceProcess, "pid:100@boot"); !fenced {
		t.Fatal("a late handle after final was not fenced")
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM late_evidence WHERE resource_id=?`, after.ResourceID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("late evidence rows = %d %v", count, err)
	}
	control, _, _ := s.BindingControl(ctx, "ctl_open")
	if string(control.Result) != `{"final":true}` {
		t.Fatalf("a final result changed: %s", control.Result)
	}
}

// The other side of the stale-proof rule: an observation started after an
// uncertain archive effect settles it, satisfies the link and permits
// finalization; until then the obligation cannot finish.
func TestCleanupLaterObservationSettlesUncertainArchive(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_archive_settle")
	thread, err := s.LinkResource(ctx, "ctl_archive_settle", 1, ResourceNativeSession, "codex|thread_settle", ActionArchive)
	if err != nil {
		t.Fatal(err)
	}
	stale, _ := s.BeginAttempt(ctx, thread, ActionArchive, "observation")
	effect, _ := s.BeginAttempt(ctx, thread, ActionArchive, "effect")
	if err := s.FinishAttempt(ctx, effect.ID, "uncertain", false, evidence); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, stale.ID, "succeeded", true, evidence); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinalizeObligation(ctx, "ctl_archive_settle", 1, json.RawMessage(`{}`)); !errors.Is(err, ErrCleanupPending) {
		t.Fatalf("finalized on a stale proof: %v", err)
	}
	covering, err := s.BeginAttempt(ctx, thread, ActionArchive, "observation")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, covering.ID, "succeeded", true, evidence); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM cleanup_attempts WHERE attempt_id=?`, effect.ID).Scan(&state); err != nil || state != "succeeded" {
		t.Fatalf("uncertain effect after a covering proof = %s %v", state, err)
	}
	if outcome, err := s.FinalizeObligation(ctx, "ctl_archive_settle", 1, json.RawMessage(`{}`)); err != nil || outcome != "cleaned" {
		t.Fatalf("finalize after a covering proof = %s %v", outcome, err)
	}
}

// A committed success stays answerable after a later cutoff: its exact replay
// returns it, while a new success for a cut-off command is refused.
func TestCompleteReplaysACommittedSuccessAfterACutoff(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	identified := func(command string) (Binding, Journal) {
		b, j := spawned(t, s, command)
		if err := s.Advance(ctx, command, "reserved", "thread_start_requested"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetNativeIdentity(ctx, command, "codex", "thread-"+command); err != nil {
			t.Fatal(err)
		}
		return b, j
	}
	member := "member-cmd_success_then_cut"
	success := Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)}
	b, j := identified("cmd_success_then_cut")
	if _, err := s.Complete(ctx, j.CommandID, "succeeded", success); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitRemoval(ctx, "ctl_after_success", b.ID, "operator", json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, j.CommandID, "succeeded", success); err != nil {
		t.Fatalf("exact replay after the cutoff = %v", err)
	}
	_, other := identified("cmd_cut_before_success")
	if _, _, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_cut_first", Source: "abandon", TargetCommandID: other.CommandID,
		OperationVersion: 1, Options: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, other.CommandID, "succeeded", success); !errors.Is(err, ErrCutOff) {
		t.Fatalf("a new success after the cutoff = %v", err)
	}
}

// Attempts a previous run left in flight end at startup: an interrupted stop
// is failed (a retry re-verifies the identity), any other effect uncertain.
func TestSettleInterruptedAttempts(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_interrupted")
	process, err := s.LinkResource(ctx, "ctl_interrupted", 1, ResourceProcess, "process-identity", ActionStop)
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.LinkResource(ctx, "ctl_interrupted", 1, ResourceNativeSession, "codex|store|thread", ActionArchive)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := s.BeginAttempt(ctx, process, ActionStop, "effect")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := s.BeginAttempt(ctx, session, ActionArchive, "effect")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SettleInterruptedAttempts(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{stop.ID: "failed", archive.ID: "uncertain"} {
		var state string
		if err := s.db.QueryRow(`SELECT state FROM cleanup_attempts WHERE attempt_id=?`, id).Scan(&state); err != nil || state != want {
			t.Fatalf("attempt %s = %q %v, want %s", id, state, err, want)
		}
	}
	if _, err := s.BeginAttempt(ctx, process, ActionStop, "effect"); err != nil {
		t.Fatalf("a stop after an interrupted stop = %v", err)
	}
	if _, err := s.BeginAttempt(ctx, session, ActionArchive, "effect"); !errors.Is(err, ErrEffectReserved) {
		t.Fatalf("an archive after an interrupted archive = %v", err)
	}
}

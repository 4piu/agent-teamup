package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func reviewAdmit(t *testing.T, s *Store, id, source, binding, command string) BindingControl {
	t.Helper()
	c, _, _, err := s.AdmitControl(context.Background(), ControlRequest{ControlID: id, Source: source,
		BindingID: binding, TargetCommandID: command, OperationVersion: 1, Options: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestReviewB1UnseenAbandonFencesLaterJournal(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	reviewAdmit(t, s, "ctl_unseen", "abandon", "", "cmd_late")
	_, _, _, err := s.CreateSpawn(ctx, spawn("cmd_late"))
	if errors.Is(err, ErrCutOff) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	cut, err := s.CommandCutOff(ctx, "cmd_late")
	if err != nil {
		t.Fatal(err)
	}
	if !cut {
		t.Fatal("abandon committed before journal, but the late journal has live effect authority")
	}
}

func TestReviewB1UnknownSpawnIsStillCancellable(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, j, _, err := s.CreateSpawn(ctx, spawn("cmd_unknown"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, j.CommandID, "outcome_unknown", Patch{}); err != nil {
		t.Fatal(err)
	}
	_, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_unknown", Source: "cancel", BindingID: b.ID,
		TargetCommandID: j.CommandID, OperationVersion: 1, Options: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if decision != "admitted" {
		t.Fatalf("unproved spawn cancellation = %s, want admitted", decision)
	}
}

func TestReviewB1D9ClosedCreatorCannotAddNewWait(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_d9_partial")
	creator, err := s.LinkResource(ctx, "ctl_d9_partial", 1, ResourceCapturedCreator, "cmd_hung", ActionSettle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LinkResource(ctx, "ctl_d9_partial", 1, ResourceProcess, "other-process", ActionStop); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseUnresolved(ctx, "ctl_d9_partial", 1, creator, CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	late, err := s.RegisterLateCreator(ctx, "cmd_hung", ResourceProcess, "late-process", ActionStop, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(late.CoveringControls) != 0 || !late.Recorded {
		t.Fatalf("D9-closed creator regained pending coverage: %+v", late)
	}
}

func TestReviewB1OldObservationCannotSettleNewUncertainArchive(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_archive")
	resource, err := s.LinkResource(ctx, "ctl_archive", 1, ResourceNativeSession, "codex|store|thread", ActionArchive)
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.BeginAttempt(ctx, resource, ActionArchive, "observation")
	if err != nil {
		t.Fatal(err)
	}
	effect, err := s.BeginAttempt(ctx, resource, ActionArchive, "effect")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, effect.ID, "uncertain", false, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, old.ID, "succeeded", true, json.RawMessage(`{"archived":true}`)); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM cleanup_attempts WHERE attempt_id=?`, effect.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "uncertain" {
		t.Fatalf("observation started before effect settled its later uncertainty: %s", state)
	}
}

func TestReviewB1MigratedJournalCannotBypassBindingCutoff(t *testing.T) {
	ctx := context.Background()
	_, s := legacyAt(t, 13)
	b, j := legacyEnroll(t, s, "cmd_legacy", "legacy-thread")
	if _, err := s.db.Exec(upgradeV14 + upgradeV15 + upgradeV16 + upgradeV17 + upgradeV18 + upgradeV19); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitRemoval(ctx, "ctl_legacy_cutoff", b.ID, "dismissal", json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	cut, err := s.CommandCutOff(ctx, j.CommandID)
	if err != nil {
		t.Fatal(err)
	}
	if !cut {
		t.Fatal("NULL captured epoch bypassed a new binding cutoff after manual migration")
	}
}

func TestReviewB1ManualMigrationCapturesPendingCoverage(t *testing.T) {
	ctx := context.Background()
	_, s := legacyAt(t, 13)
	b, _ := legacyEnroll(t, s, "cmd_pending_migration", "migration-thread")
	if _, err := s.db.Exec(`INSERT INTO binding_controls(control_id,binding_id,source,options_json,received_at,state,updated_at)
 VALUES('ctl_pending_migration',?,'dismissal','{}','2026-10-12T00:00:00Z','pending','2026-10-12T00:00:00Z')`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(upgradeV14); err != nil {
		t.Fatal(err)
	}
	links, err := s.ObligationLinks(ctx, "ctl_pending_migration", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) == 0 {
		t.Fatal("manual migration leaves pending control with no coverage of its existing unfinished journal")
	}
}

func TestReviewB1CancelFencesBindingAtAdmission(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, j, _, err := s.CreateSpawn(ctx, spawn("cmd_cancel_binding"))
	if err != nil {
		t.Fatal(err)
	}
	reviewAdmit(t, s, "ctl_cancel_binding", "cancel", b.ID, j.CommandID)
	var state string
	var tombstones int
	if err := s.db.QueryRow(`SELECT binding_state FROM bindings WHERE id=?`, b.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM binding_tombstones WHERE binding_id=?`, b.ID).Scan(&tombstones); err != nil {
		t.Fatal(err)
	}
	if state != "removing" || tombstones != 1 {
		t.Fatalf("cancel admission left binding state=%q, tombstones=%d; want removing + durable tombstone", state, tombstones)
	}
}

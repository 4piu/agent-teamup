package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

var cancelOptions = json.RawMessage(`{}`)

func spawned(t *testing.T, s *Store, command string) (Binding, Journal) {
	t.Helper()
	binding, journal, _, err := s.CreateSpawn(context.Background(), spawn(command))
	if err != nil {
		t.Fatal(err)
	}
	return binding, journal
}

// Every journal captures its binding's epoch when written; a cancel moves the
// epoch, so the spawn is cut off, and its unfinished commands become captured
// creators of the cancel.
func TestCancelCutsOffTheSpawnAndCapturesCreators(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	binding, journal := spawned(t, s, "cmd_spawn_cancel")
	if cut, err := s.CommandCutOff(ctx, journal.CommandID); err != nil || cut {
		t.Fatalf("a fresh spawn is cut off: %v %v", cut, err)
	}
	request := ControlRequest{ControlID: "ctl_cancel", Source: "cancel", BindingID: binding.ID, TargetCommandID: journal.CommandID, OperationVersion: 1, Options: cancelOptions}
	control, decision, replayed, err := s.AdmitControl(ctx, request)
	if err != nil || decision != "admitted" || replayed || control.Scope != "binding" || control.State != "pending" || control.HoldID != "ctl:ctl_cancel" {
		t.Fatalf("admit = %+v %s %v %v", control, decision, replayed, err)
	}
	if cut, err := s.CommandCutOff(ctx, journal.CommandID); err != nil || !cut {
		t.Fatalf("the cancelled spawn is not cut off: %v %v", cut, err)
	}
	links, err := s.ObligationLinks(ctx, "ctl_cancel", 1)
	if err != nil {
		t.Fatal(err)
	}
	captured := false
	for _, link := range links {
		captured = captured || (link.Kind == ResourceCapturedCreator && link.Identity == journal.CommandID && link.Disposition == "pending")
	}
	if !captured {
		t.Fatalf("spawn not captured: %+v", links)
	}
	// Replay returns the stored decision with no second epoch move; a
	// different request under the same ID conflicts.
	before, _ := s.Get(ctx, binding.ID)
	if _, decision, replayed, err := s.AdmitControl(ctx, request); err != nil || !replayed || decision != "admitted" {
		t.Fatalf("replay = %s %v %v", decision, replayed, err)
	}
	if after, _ := s.Get(ctx, binding.ID); after.Revision != before.Revision {
		t.Fatal("a replay moved the binding")
	}
	changed := request
	changed.Options = json.RawMessage(`{"other":true}`)
	if _, _, _, err := s.AdmitControl(ctx, changed); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("conflicting reuse = %v", err)
	}
}

// A spawn already terminal here keeps its result: the cancel is
// not_applicable, final, and moves no epoch.
func TestCancelAfterTerminalSpawnIsNotApplicable(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	binding, journal := spawned(t, s, "cmd_spawn_done")
	if _, err := s.db.Exec(`UPDATE journals SET terminal='succeeded',phase='terminal' WHERE command_id=?`, journal.CommandID); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Get(ctx, binding.ID)
	control, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_late_cancel", Source: "cancel", BindingID: binding.ID,
		TargetCommandID: journal.CommandID, OperationVersion: 1, Options: cancelOptions})
	if err != nil || decision != "not_applicable" || control.State != "final" {
		t.Fatalf("late cancel = %+v %s %v", control, decision, err)
	}
	if after, _ := s.Get(ctx, binding.ID); after.Revision != before.Revision {
		t.Fatal("a not_applicable cancel moved the binding")
	}
	if cut, _ := s.CommandCutOff(ctx, journal.CommandID); cut {
		t.Fatal("a not_applicable cancel cut off the spawn")
	}
	if links, _ := s.ObligationLinks(ctx, "ctl_late_cancel", 1); len(links) != 0 {
		t.Fatalf("a not_applicable cancel captured %d links", len(links))
	}
}

// Abandon is operation scope: it cuts off and forces only the target command,
// captures only it, and leaves the binding's epoch alone. An abandon naming a
// command this store never saw still records its cutoff.
func TestAbandonIsOperationScoped(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	binding, target := spawned(t, s, "cmd_abandoned")
	_, other := spawned(t, s, "cmd_unrelated")
	before, _ := s.Get(ctx, binding.ID)
	control, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_abandon", Source: "abandon", TargetCommandID: target.CommandID,
		OperationVersion: 1, Options: cancelOptions})
	if err != nil || decision != "admitted" || control.Scope != "operation" || control.BindingID != binding.ID {
		t.Fatalf("abandon = %+v %s %v", control, decision, err)
	}
	if after, _ := s.Get(ctx, binding.ID); after.Revision != before.Revision {
		t.Fatal("an abandon moved its binding")
	}
	if cut, _ := s.CommandCutOff(ctx, target.CommandID); !cut {
		t.Fatal("the abandoned command is not cut off")
	}
	if cut, _ := s.CommandCutOff(ctx, other.CommandID); cut {
		t.Fatal("an unrelated command was cut off")
	}
	var outcome string
	if err := s.db.QueryRow(`SELECT request_outcome FROM journals WHERE command_id=?`, target.CommandID).Scan(&outcome); err != nil || outcome != "forced" {
		t.Fatalf("request outcome = %q %v", outcome, err)
	}
	unknown, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_abandon_unknown", Source: "abandon", TargetCommandID: "cmd_never_seen",
		OperationVersion: 1, Options: cancelOptions})
	if err != nil || decision != "admitted" || unknown.BindingID != "" {
		t.Fatalf("abandon of an unseen command = %+v %s %v", unknown, decision, err)
	}
	if links, _ := s.ObligationLinks(ctx, "ctl_abandon_unknown", 1); len(links) != 1 || links[0].Identity != "cmd_never_seen" {
		t.Fatalf("unseen command cutoff links = %+v", links)
	}
}

func TestAdmitControlRefusesMalformedRequests(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	binding, journal := spawned(t, s, "cmd_shape")
	for name, request := range map[string]ControlRequest{
		"cancel without binding": {ControlID: "ctl_a", Source: "cancel", TargetCommandID: journal.CommandID, OperationVersion: 1, Options: cancelOptions},
		"unknown source":         {ControlID: "ctl_b", Source: "remove", BindingID: binding.ID, TargetCommandID: journal.CommandID, OperationVersion: 1, Options: cancelOptions},
		"zero version":           {ControlID: "ctl_c", Source: "cancel", BindingID: binding.ID, TargetCommandID: journal.CommandID, Options: cancelOptions},
		"invalid options":        {ControlID: "ctl_d", Source: "cancel", BindingID: binding.ID, TargetCommandID: journal.CommandID, OperationVersion: 1, Options: json.RawMessage(`{`)},
	} {
		if _, _, _, err := s.AdmitControl(ctx, request); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, _, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_e", Source: "cancel", BindingID: "bnd_other", TargetCommandID: journal.CommandID,
		OperationVersion: 1, Options: cancelOptions}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel of another binding's spawn = %v", err)
	}
}

// A journal records the core effect epoch its command was dispatched with;
// a command dispatched without one records none.
func TestJournalRecordsCoreAuthority(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	if _, _, _, err := s.CreateSpawn(WithCoreAuthority(ctx, 4), spawn("cmd_with_authority")); err != nil {
		t.Fatal(err)
	}
	if epoch, found, err := s.CoreAuthorityEpoch(ctx, "cmd_with_authority"); err != nil || !found || epoch != 4 {
		t.Fatalf("epoch = %d %v %v", epoch, found, err)
	}
	spawned(t, s, "cmd_without_authority")
	if _, found, err := s.CoreAuthorityEpoch(ctx, "cmd_without_authority"); err != nil || found {
		t.Fatalf("a command without authority recorded one: %v %v", found, err)
	}
}

// pendingUnknown leaves a spawn outcome_unknown with a record the
// reconciler can still prove (a Codex configure with a locator).
func pendingConfigure(t *testing.T, s *Store, command string) (Binding, Journal) {
	t.Helper()
	ctx := context.Background()
	b, j := spawned(t, s, command)
	if _, err := s.db.Exec(`INSERT INTO operation_reconciliations(command_id,route,target_json,state,next_attempt_at,created_at,updated_at)
 VALUES(?,'codex-app-server','{}','pending',?,?,?)`, command, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, command, "outcome_unknown", Patch{FailureCode: "state_unknown", FailureSummary: "lost"}); err != nil {
		t.Fatal(err)
	}
	return b, j
}

// Proof then cancel: the proof is a local terminal, so the cancel is
// not_applicable. Cancel then proof: the proof is late evidence only.
func TestReconciliationProofAndCancelOrder(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, j := pendingConfigure(t, s, "cmd_proof_first")
	body := &ReportBody{Terminal: "succeeded", Result: json.RawMessage(`{}`)}
	if err := s.ApplyReconciliation(ctx, j.CommandID, ProvedSuccess, json.RawMessage(`{"turn":"t"}`), body); err != nil {
		t.Fatal(err)
	}
	_, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_after_proof", Source: "cancel", BindingID: b.ID, TargetCommandID: j.CommandID,
		OperationVersion: 1, Options: cancelOptions})
	if err != nil || decision != "not_applicable" {
		t.Fatalf("cancel after proof = %s %v", decision, err)
	}
	b2, j2 := pendingConfigure(t, s, "cmd_cancel_first")
	if _, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_before_proof", Source: "cancel", BindingID: b2.ID, TargetCommandID: j2.CommandID,
		OperationVersion: 1, Options: cancelOptions}); err != nil || decision != "admitted" {
		t.Fatalf("cancel before proof = %s %v", decision, err)
	}
	if err := s.ApplyReconciliation(ctx, j2.CommandID, ProvedSuccess, json.RawMessage(`{"late":true}`), body); !errors.Is(err, ErrSuperseded) {
		t.Fatalf("proof after cancel = %v", err)
	}
	record, _, _ := s.OperationReconciliation(ctx, j2.CommandID)
	if record.State != ReconcileSuperseded || record.Classification != "" || string(record.Evidence) != `{"late":true}` {
		t.Fatalf("late record = %+v", record)
	}
	if reports, _ := s.CommandReports(ctx, j2.CommandID); len(reports) != 1 {
		t.Fatalf("a late proof wrote a report: %+v", reports)
	}
}

// A core-forced abandon before a late local proof stays forced; the proof
// is late evidence.
func TestReconciliationLateProofAfterForcedAbandon(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	_, j := pendingConfigure(t, s, "cmd_forced_first")
	if _, _, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_forced", Source: "abandon", TargetCommandID: j.CommandID,
		OperationVersion: 1, Options: cancelOptions}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyReconciliation(ctx, j.CommandID, ProvedFailure, json.RawMessage(`{}`), &ReportBody{Terminal: "failed", Code: "x", Summary: "y"}); !errors.Is(err, ErrSuperseded) {
		t.Fatalf("late proof = %v", err)
	}
	var outcome string
	if err := s.db.QueryRow(`SELECT request_outcome FROM journals WHERE command_id=?`, j.CommandID).Scan(&outcome); err != nil || outcome != "forced" {
		t.Fatalf("request outcome = %q %v", outcome, err)
	}
}

// An inspection admitted after a removal is refused; one admitted before is
// captured as the removal's creator and settles only once it is closed.
func TestInspectionsAreCapturedOrRefusedByRemoval(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, j := pendingConfigure(t, s, "cmd_inspected")
	attempt, err := s.BeginInspection(ctx, j.CommandID, ReconciliationTarget{BindingID: b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitRemoval(ctx, "ctl_inspected", b.ID, "operator", json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	if cut, err := s.InspectionCut(ctx, attempt.ID); err != nil || !cut {
		t.Fatalf("inspection captured = %v %v", cut, err)
	}
	if _, err := s.BeginInspection(ctx, j.CommandID, ReconciliationTarget{BindingID: b.ID}); err == nil {
		t.Fatal("an inspection was admitted after the removal")
	}
	settled := func() bool {
		links, _ := s.ObligationLinks(ctx, "ctl_inspected", 1)
		tx, _ := s.db.BeginTx(ctx, nil)
		defer tx.Rollback()
		if err := settleRecordedCreatorsTx(ctx, tx, "ctl_inspected", 1); err != nil {
			t.Fatal(err)
		}
		_ = tx.Commit()
		links, _ = s.ObligationLinks(ctx, "ctl_inspected", 1)
		for _, link := range links {
			if link.Kind == ResourceInspection {
				return link.Disposition == "satisfied"
			}
		}
		t.Fatal("no inspection link")
		return false
	}
	if settled() {
		t.Fatal("an open inspection settled")
	}
	if err := s.CloseInspection(ctx, attempt.ID, "closed"); err != nil {
		t.Fatal(err)
	}
	if !settled() {
		t.Fatal("a closed inspection did not settle")
	}
}

// The pending reservation listing excludes reservations whose tuple is
// recorded, receipt or not, so it can be drained past any page size.
func TestPendingReservationListingSkipsRecordedTuples(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	for _, command := range []string{"cmd_reservation_a", "cmd_reservation_b"} {
		if _, _, err := s.ReserveBinding(ctx, BindingReservationRequest{CommandID: command, InputDigest: strings.Repeat("a", 64), Operation: "worker.spawn",
			ProfileID: "default", AdapterID: "codex-app-server", SubjectNamespace: "codex"}); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishReservation(ctx, command, ReservationAttempt{}, "interrupted", "fixture", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RecordReport(ctx, "cmd_reservation_a", 0, "ordinary", ReportBody{Terminal: "failed", Code: "interrupted", Summary: "fixture"}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.ListPendingReservationReports(ctx, 1)
	if err != nil || len(pending) != 1 || pending[0].CommandID != "cmd_reservation_b" {
		t.Fatalf("pending = %+v %v", pending, err)
	}
}

package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestCommandReportLedgerRetainsLateEvidenceAndStableReplay(t *testing.T) {
	fixture, _, bootstrap, command := newAbandonCommand(t, true)
	forced, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, AbandonServiceCommandRequest{ExpectedRevision: command.Revision, Confirm: true, IdempotencyKey: "force-report-ledger"})
	if err != nil {
		t.Fatal(err)
	}
	req := ReportServiceCommandRequest{ReportKey: "report-late", Kind: "ordinary", EffectAuthority: &chat.EffectAuthority{CommandID: command.ID, Epoch: command.EffectEpoch}, Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"late"}`)}
	first, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, command.ID, req)
	if err != nil || first.Report.Application != "late_evidence" || first.Command.State != ServiceCommandForced {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	replay, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, command.ID, req)
	if err != nil || !replay.Report.Replayed || replay.Report.Application != "late_evidence" {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	req.Result = json.RawMessage(`{"echoed":"changed"}`)
	if _, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, command.ID, req); !errors.Is(err, ErrServiceCommandIdempotencyConflict) {
		t.Fatalf("changed=%v", err)
	}
	if forced.Command.State != ServiceCommandForced {
		t.Fatal("forced snapshot changed")
	}
}

func TestCommandReportLedgerRefinesUncertaintyAndRecordsConflict(t *testing.T) {
	fixture, _, bootstrap, command := newAbandonCommand(t, true)
	authority := &chat.EffectAuthority{CommandID: command.ID, Epoch: command.EffectEpoch}
	unknown := ReportServiceCommandRequest{ReportKey: "report-unknown", Kind: "ordinary", EffectAuthority: authority, Outcome: ServiceCommandOutcomeUnknown, FailureCode: "native_unknown", FailureSummary: "native result was lost"}
	first, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, command.ID, unknown)
	if err != nil || first.Command.State != ServiceCommandOutcomeUnknown || first.Report.Application != "applied" {
		t.Fatalf("unknown=%+v err=%v", first, err)
	}
	proved := ReportServiceCommandRequest{ReportKey: "report-proof", Kind: "reconciliation", EffectAuthority: authority, Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"proved"}`)}
	second, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, command.ID, proved)
	if err != nil || second.Command.State != ServiceCommandSucceeded || second.Report.Application != "applied" {
		t.Fatalf("proof=%+v err=%v", second, err)
	}
	contrary := ReportServiceCommandRequest{ReportKey: "report-conflict", Kind: "reconciliation", EffectAuthority: authority, Outcome: ServiceCommandFailed, FailureCode: "contrary", FailureSummary: "contradictory proof"}
	if receipt, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, command.ID, contrary); !errors.Is(err, ErrServiceCommandStateConflict) || receipt.Report.Application != "conflict_recorded" {
		t.Fatalf("conflict=%+v err=%v", receipt, err)
	}
	var application string
	if err := fixture.store.DB().QueryRow(`SELECT application FROM service_command_report_ledger WHERE command_id=? AND report_key=?`, command.ID, contrary.ReportKey).Scan(&application); err != nil || application != "conflict_recorded" {
		t.Fatalf("stored conflict=%q err=%v", application, err)
	}
}

func TestRecordCancelCutsOffOnceAndReplaysTuple(t *testing.T) {
	fixture, host, bootstrap, target := newAbandonCommand(t, true)
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id='worker.spawn' WHERE command_id=?`, target.ID); err != nil {
		t.Fatal(err)
	}
	target.OperationID = "worker.spawn"
	seedAbandonBinding(t, fixture, target, "spawn", "cancel-target-binding", nil, nil)
	created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"cancel"}`), IdempotencyKey: "cancel-command"})
	if err != nil {
		t.Fatal(err)
	}
	cancel, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if cancel.ID != created.Command.ID {
		t.Fatal("wrong cancel claim")
	}
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id='worker.cancel',arguments_json=? WHERE command_id=?`, `{"binding_id":"cancel-target-binding","command_id":"`+target.ID+`"}`, cancel.ID); err != nil {
		t.Fatal(err)
	}
	holdID := "cancel-obligation-hold"
	if _, err := fixture.store.DB().Exec(`INSERT INTO service_work_holds(service_id,hold_id,created_at_us) VALUES(?,?,1)`, target.ServiceID, holdID); err != nil {
		t.Fatal(err)
	}
	req := RecordServiceCommandCancelRequest{CancelCommandID: cancel.ID, Decision: "admitted", TargetEffectEpoch: target.EffectEpoch, Obligation: &CancelObligation{ID: "cancel-obligation", Revision: 1, HoldID: holdID}}
	first, err := fixture.repository.RecordServiceCommandCancel(context.Background(), target.ServiceID, bootstrap.Issued.Session.ID, target.ID, req)
	if err != nil || first.TargetFinal != "cancelling" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	current, _, _ := readServiceCommandByID(context.Background(), fixture.store.DB(), target.ID)
	if current.State != ServiceCommandCancelling || current.EffectEpoch != target.EffectEpoch+1 {
		t.Fatalf("target=%+v", current)
	}
	for id, eventType := range map[string]string{target.ID: "service.command.cancelling", cancel.ID: "service.command.succeeded"} {
		var count int
		if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE affected_entity_id=? AND event_type=?`, id, eventType).Scan(&count); err != nil || count != 1 {
			t.Fatalf("event %s for %s count=%d err=%v", eventType, id, count, err)
		}
	}
	replay, err := fixture.repository.RecordServiceCommandCancel(context.Background(), target.ServiceID, bootstrap.Issued.Session.ID, target.ID, req)
	if err != nil || !replay.Replayed {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	req.Decision = "not_applicable"
	req.Obligation = nil
	if _, err := fixture.repository.RecordServiceCommandCancel(context.Background(), target.ServiceID, bootstrap.Issued.Session.ID, target.ID, req); !errors.Is(err, ErrServiceCommandIdempotencyConflict) {
		t.Fatalf("changed=%v", err)
	}
}

func TestCancellationProofAppliesOnlyForExactAdmittedObligation(t *testing.T) {
	fixture, host, bootstrap, target := newAbandonCommand(t, true)
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id='worker.spawn' WHERE command_id=?`, target.ID); err != nil {
		t.Fatal(err)
	}
	target.OperationID = "worker.spawn"
	seedAbandonBinding(t, fixture, target, "spawn", "proof-binding", nil, nil)
	created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"cancel"}`), IdempotencyKey: "proof-cancel-command"})
	if err != nil {
		t.Fatal(err)
	}
	cancel, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle)
	if err != nil || cancel.ID != created.Command.ID {
		t.Fatalf("cancel=%+v err=%v", cancel, err)
	}
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id='worker.cancel',arguments_json=? WHERE command_id=?`, `{"binding_id":"proof-binding","command_id":"`+target.ID+`"}`, cancel.ID); err != nil {
		t.Fatal(err)
	}
	holdID := "proof-obligation-hold"
	if _, err := fixture.store.DB().Exec(`INSERT INTO service_work_holds(service_id,hold_id,created_at_us) VALUES(?,?,1)`, target.ServiceID, holdID); err != nil {
		t.Fatal(err)
	}
	obligation := &CancelObligation{ID: "proof-obligation", Revision: 2, HoldID: holdID}
	if _, err := fixture.repository.RecordServiceCommandCancel(context.Background(), target.ServiceID, bootstrap.Issued.Session.ID, target.ID, RecordServiceCommandCancelRequest{CancelCommandID: cancel.ID, Decision: "admitted", TargetEffectEpoch: target.EffectEpoch, Obligation: obligation}); err != nil {
		t.Fatal(err)
	}
	// Losing the service session may turn an in-flight cancellation into
	// uncertainty. The admitted obligation still lets its exact proof refine it.
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET state='outcome_unknown',revision=revision+1,terminal_at_us=updated_at_us,terminal_code='service_session_lost',terminal_summary='service session lost during cancellation',reporting_session_id=NULL WHERE command_id=?`, target.ID); err != nil {
		t.Fatal(err)
	}
	bad := ReportServiceCommandRequest{ReportKey: "cancel-proof-bad", Kind: "cancellation", EffectAuthority: &chat.EffectAuthority{CommandID: target.ID, Epoch: target.EffectEpoch}, Outcome: ServiceCommandCancelled, Obligation: &CancelObligation{ID: obligation.ID, Revision: 3, HoldID: holdID}}
	if _, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, target.ID, bad); !errors.Is(err, ErrServiceCommandStateConflict) {
		t.Fatalf("mismatched proof=%v", err)
	}
	proof := bad
	proof.ReportKey = "cancel-proof"
	proof.Obligation = obligation
	result, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, target.ID, proof)
	if err != nil || result.Command.State != ServiceCommandCancelled || result.Report.Application != "applied" {
		t.Fatalf("proof=%+v err=%v", result, err)
	}
	replay, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, target.ID, proof)
	if err != nil || !replay.Report.Replayed || replay.Report.Application != "applied" {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	duplicate := proof
	duplicate.ReportKey = "cancel-proof-duplicate"
	dupResult, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, target.ID, duplicate)
	if err != nil || dupResult.Report.Application != "duplicate" || dupResult.Command.State != ServiceCommandCancelled {
		t.Fatalf("cross-key duplicate=%+v err=%v", dupResult, err)
	}
	ordinary := ReportServiceCommandRequest{ReportKey: "late-success", Kind: "ordinary", EffectAuthority: proof.EffectAuthority, Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"late"}`)}
	late, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, target.ID, ordinary)
	if err != nil || late.Report.Application != "late_evidence" || late.Command.State != ServiceCommandCancelled {
		t.Fatalf("late=%+v err=%v", late, err)
	}
}

func TestCancellationReportWithoutAuthorityIsRefused(t *testing.T) {
	fixture, _, bootstrap, command := newAbandonCommand(t, true)
	req := ReportServiceCommandRequest{ReportKey: "cancel-no-authority", Kind: "cancellation", Outcome: ServiceCommandCancelled, Obligation: &CancelObligation{ID: "obligation", Revision: 1, HoldID: "hold"}}
	if _, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, command.ID, req); !errors.Is(err, ErrServiceCommandInvalid) {
		t.Fatalf("missing authority = %v", err)
	}
}

func TestCancellationProofAfterForceIsLateEvidence(t *testing.T) {
	fixture, host, bootstrap, target := newAbandonCommand(t, true)
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id='worker.spawn' WHERE command_id=?`, target.ID); err != nil {
		t.Fatal(err)
	}
	target.OperationID = "worker.spawn"
	seedAbandonBinding(t, fixture, target, "spawn", "forced-proof-binding", nil, nil)
	created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"cancel"}`), IdempotencyKey: "forced-proof-cancel"})
	if err != nil {
		t.Fatal(err)
	}
	cancel, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle)
	if err != nil || cancel.ID != created.Command.ID {
		t.Fatalf("cancel=%+v err=%v", cancel, err)
	}
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id='worker.cancel',arguments_json=? WHERE command_id=?`, `{"binding_id":"forced-proof-binding","command_id":"`+target.ID+`"}`, cancel.ID); err != nil {
		t.Fatal(err)
	}
	holdID := "forced-proof-hold"
	if _, err := fixture.store.DB().Exec(`INSERT INTO service_work_holds(service_id,hold_id,created_at_us) VALUES(?,?,1)`, target.ServiceID, holdID); err != nil {
		t.Fatal(err)
	}
	obligation := &CancelObligation{ID: "forced-proof-obligation", Revision: 1, HoldID: holdID}
	if _, err := fixture.repository.RecordServiceCommandCancel(context.Background(), target.ServiceID, bootstrap.Issued.Session.ID, target.ID, RecordServiceCommandCancelRequest{CancelCommandID: cancel.ID, Decision: "admitted", TargetEffectEpoch: target.EffectEpoch, Obligation: obligation}); err != nil {
		t.Fatal(err)
	}
	current, _, err := readServiceCommandByID(context.Background(), fixture.store.DB(), target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, target.ID, AbandonServiceCommandRequest{ExpectedRevision: current.Revision, Confirm: true, IdempotencyKey: "force-before-proof"}); err != nil {
		t.Fatal(err)
	}
	proof := ReportServiceCommandRequest{ReportKey: "forced-cancel-proof", Kind: "cancellation", EffectAuthority: &chat.EffectAuthority{CommandID: target.ID, Epoch: target.EffectEpoch}, Outcome: ServiceCommandCancelled, Obligation: obligation}
	result, err := fixture.repository.ReportServiceCommandEvidence(context.Background(), bootstrap.Issued.Handle, target.ID, proof)
	if err != nil || result.Report.Application != "late_evidence" || result.Command.State != ServiceCommandForced {
		t.Fatalf("forced proof=%+v err=%v", result, err)
	}
}

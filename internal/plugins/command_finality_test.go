package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/storage"
)

func TestServiceCommandFinalityProjectionKeepsUncertaintyRefinable(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	created, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"late"}`), IdempotencyKey: "finality",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Command.RequestOutcome != nil || created.Command.EffectEpoch != 1 {
		t.Fatalf("accepted=%+v", created.Command)
	}
	claimed, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle)
	if err != nil || claimed == nil || claimed.RequestOutcome != nil {
		t.Fatalf("claim=%+v err=%v", claimed, err)
	}
	unknown, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandOutcomeUnknown, FailureCode: "lost_reply", FailureSummary: "reply was lost"})
	if err != nil || unknown.RequestOutcome != nil || unknown.TerminalAt == nil {
		t.Fatalf("uncertain observation=%+v err=%v", unknown, err)
	}
	encoded, err := json.Marshal(unknown)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &document); err != nil || string(document["request_outcome"]) != "null" {
		t.Fatalf("uncertain request_outcome=%s err=%v", document["request_outcome"], err)
	}
	proved, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"late"}`)})
	if err != nil || proved.RequestOutcome == nil || *proved.RequestOutcome != ServiceCommandSucceeded {
		t.Fatalf("proved=%+v err=%v", proved, err)
	}
	if _, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandFailed, FailureCode: "contradiction", FailureSummary: "different outcome"}); !errors.Is(err, ErrServiceCommandStateConflict) {
		t.Fatalf("contradictory final proof=%v", err)
	}
}

func TestCancellingServiceLossPreservesCutoffAndCleanupHolds(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	created, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"cancel"}`), IdempotencyKey: "cancelling-loss",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	// C1 exercises a committed cutoff at the database boundary. Admission
	// through record-cancel and its outbox/hold handover belong to C3/C4.
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET state='cancelling',
effect_epoch=2,effect_cutoff_reason='cancel' WHERE command_id=?`, created.Command.ID); err != nil {
		t.Fatal(err)
	}
	holds, err := storage.ReadWorkHolds(ctx, fixture.store)
	if err != nil || holds.CommandDispatch != 1 {
		t.Fatalf("cancelling hold=%+v err=%v", holds, err)
	}
	if err := fixture.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "test_loss"); err != nil {
		t.Fatal(err)
	}
	unknown, err := fixture.repository.GetServiceCommand(ctx, fixture.actor, created.Command.ID)
	if err != nil || unknown.State != ServiceCommandOutcomeUnknown || unknown.RequestOutcome != nil || unknown.EffectEpoch != 2 || unknown.EffectCutoffReason != "cancel" {
		t.Fatalf("lost cancelling command=%+v err=%v", unknown, err)
	}
	if count := queryPluginCount(t, fixture.store, `SELECT count(*) FROM plugin_service_commands WHERE state IN ('accepted','dispatched','cancelling')`); count != 0 {
		t.Fatalf("redispatchable or live cancelled work=%d", count)
	}
}

func TestForcedCommandCannotReportOrdinarySuccess(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	created, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"forced"}`), IdempotencyKey: "forced-foundation",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET state='forced',
effect_epoch=2,effect_cutoff_reason='abandon',terminal_at_us=updated_at_us,
terminal_code='forced',terminal_summary='request abandoned' WHERE command_id=?`, created.Command.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, created.Command.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"forced"}`)}); !errors.Is(err, ErrServiceCommandStateConflict) {
		t.Fatalf("ordinary report after forced=%v", err)
	}
	forced, err := fixture.repository.GetServiceCommand(ctx, fixture.actor, created.Command.ID)
	if err != nil || forced.State != ServiceCommandForced || forced.RequestOutcome == nil || *forced.RequestOutcome != ServiceCommandForced {
		t.Fatalf("forced=%+v err=%v", forced, err)
	}
	// C4 will retain this report as late evidence, not turn it into success.
}

func TestCutOffUncertainCommandCannotRefineThroughOrdinaryReport(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	created, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"cut"}`), IdempotencyKey: "cutoff-refinement",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, created.Command.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandOutcomeUnknown, FailureCode: "uncertain", FailureSummary: "not proved"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET effect_epoch=2,effect_cutoff_reason='cancel' WHERE command_id=?`, created.Command.ID); err != nil {
		t.Fatal(err)
	}
	for _, report := range []ReportServiceCommandRequest{
		{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"cut"}`)},
		{Outcome: ServiceCommandFailed, FailureCode: "late_failure", FailureSummary: "late result"},
	} {
		if _, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, created.Command.ID, report); !errors.Is(err, ErrServiceCommandStateConflict) {
			t.Fatalf("post-cutoff ordinary refinement=%v", err)
		}
	}
	retained, err := fixture.repository.GetServiceCommand(ctx, fixture.actor, created.Command.ID)
	if err != nil || retained.RequestOutcome != nil || retained.State != ServiceCommandOutcomeUnknown {
		t.Fatalf("post-cutoff request became final: %+v err=%v", retained, err)
	}
}

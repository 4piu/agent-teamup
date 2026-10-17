package store

import (
	"context"
	"errors"
	"testing"
)

func reserveRecovery(t *testing.T, state *Store, source, command string) {
	t.Helper()
	ready := recoveryReadyBinding(t, state, source)
	_, _, _, err := state.Reserve(context.Background(), MutationRequest{
		CommandID: command, InputDigest: digest(command), BindingID: ready.ID, Operation: "controller.acquire", ExpectedRevision: ready.Revision,
		Origin: JournalOriginManagerRecovery, SourceAcquisitionID: ready.DesiredSourceAcquisitionID, ServiceContext: &recoveryServiceContext,
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The core issues a recovery its own epoch; it is stored once on the
// recovery journal and never on another command's journal.
func TestRecoveryAuthorityEpochIsWrittenOnceOnTheRecoveryJournal(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	const command = "cmd_manager_recovery_authority_once"
	reserveRecovery(t, state, "cmd_recovery_authority_source", command)
	if _, found, err := state.CoreAuthorityEpoch(ctx, command); err != nil || found {
		t.Fatalf("epoch before registration: found=%v err=%v", found, err)
	}
	if err := state.RecordRecoveryAuthority(ctx, command, 1); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordRecoveryAuthority(ctx, command, 1); err != nil {
		t.Fatalf("exact replay: %v", err)
	}
	if err := state.RecordRecoveryAuthority(ctx, command, 2); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("a different epoch replaced the first: %v", err)
	}
	if epoch, found, err := state.CoreAuthorityEpoch(ctx, command); err != nil || !found || epoch != 1 {
		t.Fatalf("epoch = %d found=%v err=%v", epoch, found, err)
	}
	if err := state.RecordRecoveryAuthority(ctx, "cmd_recovery_authority_source", 1); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("an ordinary command's journal took a recovery epoch: %v", err)
	}
	if err := state.RecordRecoveryAuthority(ctx, command, 0); err == nil {
		t.Fatal("accepted epoch 0")
	}
}

// A recovery that registered reports its terminal through the recovery
// authority's own finalizer, under a stable key and its captured epoch, and
// never as an ordinary command report. One that never registered has nothing
// to report against.
func TestRecoveryTerminalWritesOneRecoveryReportOnlyAfterRegistration(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	const registered, unregistered = "cmd_manager_recovery_registered", "cmd_manager_recovery_unregistered"
	reserveRecovery(t, state, "cmd_recovery_report_source_a", registered)
	if err := state.RecordRecoveryAuthority(ctx, registered, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, registered, "outcome_unknown", Patch{FailureCode: "state_unknown", FailureSummary: "native resume result is unknown"}); err != nil {
		t.Fatal(err)
	}
	reports, err := state.CommandReports(ctx, registered)
	if err != nil || len(reports) != 1 {
		t.Fatalf("registered recovery reports = %+v err=%v", reports, err)
	}
	report := reports[0]
	if report.Kind != "recovery" || report.Key != RecoveryReportKey(registered) || report.EffectEpoch != 4 || report.State != "pending" ||
		report.Body.Terminal != "outcome_unknown" || report.Body.Code != "state_unknown" {
		t.Fatalf("recovery report = %+v", report)
	}
	if _, found, err := state.OrdinaryReport(ctx, registered); err != nil || found {
		t.Fatalf("a recovery wrote an ordinary report: found=%v err=%v", found, err)
	}
	if err := state.AcknowledgeReport(ctx, report.Key, "applied"); err != nil {
		t.Fatal(err)
	}

	other := testStore(t, testProjectID)
	reserveRecovery(t, other, "cmd_recovery_report_source_b", unregistered)
	if _, err := other.Complete(ctx, unregistered, "failed", Patch{FailureCode: "registration_unavailable", FailureSummary: "registration was unavailable"}); err != nil {
		t.Fatal(err)
	}
	if reports, err := other.CommandReports(ctx, unregistered); err != nil || len(reports) != 0 {
		t.Fatalf("an unregistered recovery wrote reports: %+v err=%v", reports, err)
	}
}

// A definite pre-effect enrollment failure frees its locator and the claim it
// made on the conversation, so a later explicit enrollment can adopt it.
func TestFailedEnrollmentReleasesItsOwnershipClaimWithTheLocator(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_enroll_rejected", "rejected-conversation"))
	if err != nil {
		t.Fatal(err)
	}
	if o := ownership(t, s, "rejected-conversation"); o.State != OwnershipOwned || o.BindingID != b.ID {
		t.Fatalf("enrollment did not claim its conversation: %+v", o)
	}
	if _, err := s.Complete(ctx, "cmd_enroll_rejected", "failed", Patch{FailureCode: "busy", FailureSummary: "active controller", ClearNativeLocator: true}); err != nil {
		t.Fatal(err)
	}
	if o := ownership(t, s, "rejected-conversation"); o.State != OwnershipReleased {
		t.Fatalf("the failed enrollment kept its claim: %+v", o)
	}
	if _, _, _, err := s.CreateEnroll(ctx, scopedEnroll("cmd_enroll_retry", "rejected-conversation")); err != nil {
		t.Fatalf("explicit retry on the released conversation: %v", err)
	}
	if o := ownership(t, s, "rejected-conversation"); o.State != OwnershipOwned || o.Revision < 3 {
		t.Fatalf("the retry did not take a fresh claim: %+v", o)
	}
}

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

var recoveryServiceContext = ServiceContext{
	ServiceID: "svc_recovery", EnablementRevision: 7, IntentionalStopCount: 3,
}

func TestAutomaticRecoveryReservationConsumesExactSourceAndNeverReports(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	ready := recoveryReadyBinding(t, state, "cmd_recovery_source")
	source := ready.DesiredSourceAcquisitionID
	command, inputDigest := "cmd_manager_recovery_fixture", digest("manager-recovery-fixture")
	request := MutationRequest{
		CommandID: command, InputDigest: inputDigest, BindingID: ready.ID, Operation: "controller.acquire", ExpectedRevision: ready.Revision,
		Origin: JournalOriginManagerRecovery, SourceAcquisitionID: source, ServiceContext: &recoveryServiceContext,
	}
	reserved, journal, replay, err := state.Reserve(ctx, request)
	if err != nil || replay || !reserved.RecoveryAttemptConsumed || journal.Origin != JournalOriginManagerRecovery || journal.SourceAcquisitionID != source || journal.ReportPending {
		t.Fatalf("reserve: binding=%+v journal=%+v replay=%v err=%v", reserved, journal, replay, err)
	}
	if replayed, _, wasReplay, replayErr := state.Reserve(ctx, request); replayErr != nil || !wasReplay || replayed.ActiveCommandID != command {
		t.Fatalf("same recovery pass did not replay reservation: binding=%+v replay=%v err=%v", replayed, wasReplay, replayErr)
	}
	unknown, err := state.Complete(ctx, command, "outcome_unknown", Patch{FailureCode: "state_unknown", FailureSummary: "native resume result is unknown"})
	if err != nil || !unknown.DesiredRunning || !unknown.RecoveryAttemptConsumed || unknown.DesiredSourceAcquisitionID != source {
		t.Fatalf("unknown completion changed source intent: %+v err=%v", unknown, err)
	}
	journal, found, err := state.Journal(ctx, command)
	if err != nil || !found || journal.ReportPending || journal.Terminal != "outcome_unknown" {
		t.Fatalf("internal terminal became reportable: %+v found=%v err=%v", journal, found, err)
	}
	reports, err := state.PendingReports(ctx, 100)
	if err != nil || len(reports) != 0 {
		t.Fatalf("internal recovery leaked a core report: %+v err=%v", reports, err)
	}
	candidates, err := state.ListRecoveryCandidates(ctx)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("consumed source was scheduled again: %+v err=%v", candidates, err)
	}
}

func TestTwoAutomaticPassesAndExplicitAcquireRaceReserveOnePhysicalAcquisition(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	ready := recoveryReadyBinding(t, state, "cmd_recovery_race_source")
	recovery := MutationRequest{
		CommandID: "cmd_manager_recovery_race", InputDigest: digest("manager-recovery-race"), BindingID: ready.ID,
		Operation: "controller.acquire", ExpectedRevision: ready.Revision, Origin: JournalOriginManagerRecovery,
		SourceAcquisitionID: ready.DesiredSourceAcquisitionID, ServiceContext: &recoveryServiceContext,
	}
	explicit := MutationRequest{
		CommandID: "cmd_explicit_recovery_race", InputDigest: digest("explicit-recovery-race"), BindingID: ready.ID,
		Operation: "controller.acquire", ExpectedRevision: ready.Revision, ServiceContext: &recoveryServiceContext,
	}
	start := make(chan struct{})
	type result struct {
		err    error
		replay bool
	}
	results := make(chan result, 3)
	var group sync.WaitGroup
	for _, request := range []MutationRequest{recovery, recovery, explicit} {
		request := request
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			_, _, replay, err := state.Reserve(ctx, request)
			results <- result{err: err, replay: replay}
		}()
	}
	close(start)
	group.Wait()
	close(results)
	fresh := 0
	for result := range results {
		if result.err == nil {
			if !result.replay {
				fresh++
			}
			continue
		}
		if !errors.Is(result.err, ErrRevision) && !errors.Is(result.err, ErrReserved) {
			t.Fatalf("unexpected race result: %v", result.err)
		}
	}
	if fresh != 1 {
		t.Fatalf("fresh physical acquisition reservations=%d want 1", fresh)
	}
	var journals int
	if err := state.db.QueryRowContext(ctx, `SELECT count(*) FROM journals WHERE binding_id=? AND operation='controller.acquire'`, ready.ID).Scan(&journals); err != nil || journals != 1 {
		t.Fatalf("acquire journals=%d err=%v", journals, err)
	}
}

func TestFailedAndUnknownRecoveryRemainConsumedAcrossReopen(t *testing.T) {
	for _, terminal := range []string{"failed", "outcome_unknown"} {
		t.Run(terminal, func(t *testing.T) {
			ctx := context.Background()
			directory := t.TempDir()
			if err := os.Chmod(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(directory, "state.sqlite3")
			state, err := Open(ctx, path, testProjectID)
			if err != nil {
				t.Fatal(err)
			}
			ready := recoveryReadyBinding(t, state, "cmd_recovery_reopen_"+terminal)
			request := MutationRequest{
				CommandID: "cmd_manager_recovery_reopen_" + terminal, InputDigest: digest("manager-recovery-reopen-" + terminal),
				BindingID: ready.ID, Operation: "controller.acquire", ExpectedRevision: ready.Revision,
				Origin: JournalOriginManagerRecovery, SourceAcquisitionID: ready.DesiredSourceAcquisitionID, ServiceContext: &recoveryServiceContext,
			}
			if _, _, _, err := state.Reserve(ctx, request); err != nil {
				t.Fatal(err)
			}
			finished, err := state.Complete(ctx, request.CommandID, terminal, Patch{FailureCode: "provider_unavailable", FailureSummary: "automatic exact-ID recovery did not succeed"})
			if err != nil || !finished.RecoveryAttemptConsumed || !finished.DesiredRunning {
				t.Fatalf("finish=%+v err=%v", finished, err)
			}
			if err := state.Close(); err != nil {
				t.Fatal(err)
			}
			state, err = Open(ctx, path, testProjectID)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			reopened, err := state.Get(ctx, ready.ID)
			if err != nil || !reopened.RecoveryAttemptConsumed || reopened.DesiredSourceAcquisitionID != ready.DesiredSourceAcquisitionID || reopened.LastFailure == nil {
				t.Fatalf("reopened=%+v err=%v", reopened, err)
			}
			for tick := 0; tick < 2; tick++ {
				candidates, err := state.ListRecoveryCandidates(ctx)
				if err != nil || len(candidates) != 0 {
					t.Fatalf("tick %d candidates=%+v err=%v", tick, candidates, err)
				}
			}
			if _, journal, replay, err := state.Reserve(ctx, request); err != nil || !replay || journal.Terminal != terminal || journal.ReportPending {
				t.Fatalf("terminal replay: journal=%+v replay=%v err=%v", journal, replay, err)
			}
			later := request
			later.CommandID += "_later"
			later.InputDigest = digest(later.CommandID)
			later.ExpectedRevision = reopened.Revision
			if _, _, _, err := state.Reserve(ctx, later); !errors.Is(err, ErrUnsafeState) {
				t.Fatalf("later pass minted another source attempt: %v", err)
			}
			reports, err := state.PendingReports(ctx, 100)
			if err != nil || len(reports) != 0 {
				t.Fatalf("internal terminal reports=%+v err=%v", reports, err)
			}
		})
	}
}

func TestAutomaticRecoveryCrashBeforeAndAfterReservation(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	ready := recoveryReadyBinding(t, state, "cmd_recovery_crash_source")
	candidates, err := state.ListRecoveryCandidates(ctx)
	if err != nil || len(candidates) != 1 || candidates[0].ID != ready.ID {
		t.Fatalf("pre-reservation crash lost candidate: %+v err=%v", candidates, err)
	}
	request := MutationRequest{
		CommandID: "cmd_manager_recovery_crash", InputDigest: digest("manager-recovery-crash"), BindingID: ready.ID,
		Operation: "controller.acquire", ExpectedRevision: ready.Revision, Origin: JournalOriginManagerRecovery,
		SourceAcquisitionID: ready.DesiredSourceAcquisitionID, ServiceContext: &recoveryServiceContext,
	}
	if _, _, _, err := state.Reserve(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, err := state.BeginRestartReconciliation(ctx); err != nil {
		t.Fatal(err)
	}
	reconciled, err := state.ReconcileAbandoned(ctx, request.CommandID, EvidenceNoEffect, Patch{FailureCode: "manager_restarted", FailureSummary: "manager stopped before native resume"})
	if err != nil || !reconciled.RecoveryAttemptConsumed || !reconciled.DesiredRunning {
		t.Fatalf("post-reservation crash lost consumption: %+v err=%v", reconciled, err)
	}
	candidates, err = state.ListRecoveryCandidates(ctx)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("post-reservation crash minted another attempt: %+v err=%v", candidates, err)
	}
	journal, found, err := state.Journal(ctx, request.CommandID)
	if err != nil || !found || journal.Terminal != "failed" || journal.ReportPending {
		t.Fatalf("crash reconciliation became reportable: %+v found=%v err=%v", journal, found, err)
	}
}

func TestAutomaticRecoveryRequiresExactExitedProcessAndOwnerHandback(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	ready := recoveryReadyBinding(t, state, "cmd_recovery_proof_source")
	request := MutationRequest{
		CommandID: "cmd_manager_recovery_proof", InputDigest: digest("manager-recovery-proof"), BindingID: ready.ID,
		Operation: "controller.acquire", ExpectedRevision: ready.Revision, Origin: JournalOriginManagerRecovery,
		SourceAcquisitionID: ready.DesiredSourceAcquisitionID, ServiceContext: &recoveryServiceContext,
	}
	if _, err := state.db.ExecContext(ctx, `UPDATE native_processes SET exited=0 WHERE binding_id=?`, ready.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := state.Reserve(ctx, request); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("surviving writer accepted: %v", err)
	}
	if err := state.MarkNativeProcessExited(ctx, ready.ID, ready.DesiredSourceAcquisitionID); err != nil {
		t.Fatal(err)
	}
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET control_owner=json_set(control_owner,'$.control_mode','managed') WHERE id=?`, ready.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := state.Reserve(ctx, request); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("owner without handback accepted: %v", err)
	}
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET control_owner=json_set(control_owner,'$.control_mode','byoc'),member_id='member-wrong' WHERE id=?`, ready.ID); err != nil {
		t.Fatal(err)
	}
	// The member is part of the retained binding identity. Changing it does not
	// fabricate a second source, but the real adapter must still return this
	// exact member before completion; reservation alone cannot query native state.
	if _, _, _, err := state.Reserve(ctx, request); err != nil {
		t.Fatalf("exact durable process/owner proof rejected: %v", err)
	}
}

func TestIntentEstablishmentPauseReleaseAndAuthoritySuppression(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	healthy := recoveryHealthyBinding(t, state, "cmd_recovery_intent")
	if !healthy.DesiredRunning || healthy.DesiredSourceAcquisitionID == "" || healthy.RecoveryAttemptConsumed || healthy.ServiceID != recoveryServiceContext.ServiceID {
		t.Fatalf("successful creation did not establish intent: %+v", healthy)
	}
	if _, _, _, err := state.Reserve(ctx, MutationRequest{CommandID: "cmd_bad_release", InputDigest: digest("bad-release"), BindingID: healthy.ID, Operation: "controller.release", ExpectedRevision: healthy.Revision + 1}); !errors.Is(err, ErrRevision) {
		t.Fatalf("pre-reservation rejection=%v", err)
	}
	unchanged, _ := state.Get(ctx, healthy.ID)
	if !unchanged.DesiredRunning {
		t.Fatal("rejected release suppressed intent")
	}
	configured, _, _, err := state.Reserve(ctx, MutationRequest{
		CommandID: "cmd_intent_configure", InputDigest: digest("intent-configure"), BindingID: healthy.ID,
		Operation: "worker.configure", ExpectedRevision: healthy.Revision, TargetSettings: &healthy.RequestedSettings,
	})
	if err != nil || !configured.DesiredRunning {
		t.Fatalf("Configure changed intent: %+v err=%v", configured, err)
	}
	if _, err := state.Complete(ctx, "cmd_intent_configure", "failed", Patch{}); err != nil {
		t.Fatal(err)
	}
	healthy, _ = state.Get(ctx, healthy.ID)
	paused, _, _, err := state.ReservePause(ctx, MutationRequest{CommandID: "cmd_intent_pause", InputDigest: digest("intent-pause"), BindingID: healthy.ID, Operation: "controller.pause", ExpectedRevision: healthy.Revision})
	if err != nil || paused.DesiredRunning {
		t.Fatalf("accepted Pause did not suppress intent: %+v err=%v", paused, err)
	}

	other := recoveryHealthyBinding(t, state, "cmd_recovery_release")
	releasing, _, _, err := state.Reserve(ctx, MutationRequest{CommandID: "cmd_intent_release", InputDigest: digest("intent-release"), BindingID: other.ID, Operation: "controller.release", ExpectedRevision: other.Revision})
	if err != nil || releasing.DesiredRunning {
		t.Fatalf("accepted release did not suppress intent: %+v err=%v", releasing, err)
	}

	third := recoveryHealthyBinding(t, state, "cmd_recovery_authority")
	changed := recoveryServiceContext
	changed.IntentionalStopCount++
	if err := state.SuppressMismatchedRecovery(ctx, changed); err != nil {
		t.Fatal(err)
	}
	third, _ = state.Get(ctx, third.ID)
	if third.DesiredRunning {
		t.Fatalf("intent survived intentional-stop authority change: %+v", third)
	}
}

func TestRecoveredIncompleteCreationDoesNotManufactureRunningIntent(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	request := spawn("cmd_recovery_incomplete_creation")
	request.ServiceContext = &recoveryServiceContext
	binding, _, _, err := state.CreateSpawn(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, state, request.CommandID)
	if err := state.SetNativeIdentity(ctx, request.CommandID, binding.SubjectNamespace, "native-incomplete-creation"); err != nil {
		t.Fatal(err)
	}
	member := "member-incomplete-creation"
	reconciled, err := state.Complete(ctx, request.CommandID, "succeeded", Patch{MemberID: &member, RecoveredControllerAbsent: true})
	if err != nil || reconciled.DesiredRunning || reconciled.ControllerState != "none" {
		t.Fatalf("late creation reconciliation established intent: %+v err=%v", reconciled, err)
	}
}

func TestRecoveryCandidateSchedulingDoesNotStarveBehindHealthyWorkers(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	ready := recoveryReadyBinding(t, state, "cmd_recovery_after_many_healthy")
	_, err := state.db.ExecContext(ctx, `WITH RECURSIVE sequence(value) AS (
SELECT 1 UNION ALL SELECT value+1 FROM sequence WHERE value<1001
)
INSERT INTO bindings(
 id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,profile_snapshot,revision,
 binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,
 created_at,updated_at,desired_running,desired_source_acquisition_id,service_id,enablement_revision,intentional_stop_count
)
SELECT printf('healthy_%04d',value),printf('cmd_healthy_%04d',value),'default','codex-app-server','1','codex','{}',1,
 'managed','available','ready','idle','online','ready','2000-01-01T00:00:00Z','2000-01-01T00:00:00Z',1,
 printf('cmd_healthy_%04d/1',value),?,?,? FROM sequence`, recoveryServiceContext.ServiceID, recoveryServiceContext.EnablementRevision, recoveryServiceContext.IntentionalStopCount)
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := state.ListRecoveryCandidates(ctx)
	if err != nil || len(candidates) != 1 || candidates[0].ID != ready.ID {
		t.Fatalf("candidates=%d first=%+v err=%v", len(candidates), func() Binding {
			if len(candidates) == 0 {
				return Binding{}
			}
			return candidates[0]
		}(), err)
	}
}

func TestPausedAcquireEstablishesIntentOnlyAtFinalize(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	healthy := recoveryHealthyBinding(t, state, "cmd_recovery_paused_resume")
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET pause_state='paused',controller_state='none',attachment_state='unknown',desired_running=0 WHERE id=?`, healthy.ID); err != nil {
		t.Fatal(err)
	}
	paused, _ := state.Get(ctx, healthy.ID)
	request := MutationRequest{
		CommandID: "cmd_recovery_finalize_resume", InputDigest: digest("recovery-finalize-resume"), BindingID: paused.ID,
		Operation: "controller.acquire", ExpectedRevision: paused.Revision, ServiceContext: &recoveryServiceContext,
	}
	if _, _, _, err := state.Reserve(ctx, request); err != nil {
		t.Fatal(err)
	}
	attached, err := state.Complete(ctx, request.CommandID, "succeeded", Patch{})
	if err != nil || attached.DesiredRunning {
		t.Fatalf("pre-finalize acquire established intent: %+v err=%v", attached, err)
	}
	finalized, err := state.FinalizeResume(ctx, request.CommandID)
	if err != nil || !finalized.DesiredRunning || finalized.DesiredSourceAcquisitionID == "" {
		t.Fatalf("FinalizeResume did not establish intent: %+v err=%v", finalized, err)
	}
}

func recoveryHealthyBinding(t *testing.T, state *Store, command string) Binding {
	t.Helper()
	ctx := context.Background()
	request := spawn(command)
	request.ServiceContext = &recoveryServiceContext
	binding, journal, _, err := state.CreateSpawn(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, command, nativeIdentity(len(command)+500)); err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, state, command)
	if err := state.SetNativeIdentity(ctx, command, binding.SubjectNamespace, "native-"+command); err != nil {
		t.Fatal(err)
	}
	binding, err = state.Get(ctx, binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	claim := ControlClaim{EffectEpoch: 1, CommandID: command, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: "Recovery worker", BindingID: binding.ID, AcquisitionID: AcquisitionID(journal)}
	owner := ControlOwner{ControlMode: "managed", ServiceID: recoveryServiceContext.ServiceID, EnablementRevision: recoveryServiceContext.EnablementRevision, BindingID: binding.ID, AcquisitionID: claim.AcquisitionID, Revision: 1}
	if _, err := state.PrepareControlClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if _, err := state.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, "member-"+command, owner); err != nil {
		t.Fatal(err)
	}
	done, err := state.Complete(ctx, command, "succeeded", Patch{})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.AcknowledgeReport(ctx, OrdinaryReportKey(command), "applied"); err != nil {
		t.Fatal(err)
	}
	return done
}

func recoveryReadyBinding(t *testing.T, state *Store, command string) Binding {
	t.Helper()
	ctx := context.Background()
	healthy := recoveryHealthyBinding(t, state, command)
	if _, err := state.BeginRestartReconciliation(ctx); err != nil {
		t.Fatal(err)
	}
	if err := state.MarkNativeProcessExited(ctx, healthy.ID, healthy.DesiredSourceAcquisitionID); err != nil {
		t.Fatal(err)
	}
	current, err := state.Get(ctx, healthy.ID)
	if err != nil || current.ControlOwner == nil {
		t.Fatalf("read owner: %+v err=%v", current, err)
	}
	release := ControlRelease{MemberID: current.MemberID, Owner: *current.ControlOwner}
	if err := state.PrepareControlRelease(ctx, release); err != nil {
		t.Fatal(err)
	}
	if err := state.ConfirmControlRelease(ctx, release); err != nil {
		t.Fatal(err)
	}
	current, err = state.Get(ctx, healthy.ID)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := state.ReconcileRecordedControllerAbsent(ctx, current.ID, current.Revision, healthy.DesiredSourceAcquisitionID)
	if err != nil {
		t.Fatal(err)
	}
	return ready
}

// Promotion for the on setting marks running intent on active, unpaused
// bindings owned under the current service and enablement, stamping the
// current context so recovery accepts them. Paused, removed and
// stale-authority bindings stay as they are.
func TestPromoteForServerStartSelectsOnlyEligibleBindings(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	stopped := recoveryReadyBinding(t, state, "cmd_promote_stopped")
	running := recoveryReadyBinding(t, state, "cmd_promote_running")
	paused := recoveryHealthyBinding(t, state, "cmd_promote_paused")
	if _, _, _, err := state.ReservePause(ctx, MutationRequest{CommandID: "cmd_promote_pause", InputDigest: digest("promote-pause"),
		BindingID: paused.ID, Operation: "controller.pause", ExpectedRevision: paused.Revision}); err != nil {
		t.Fatal(err)
	}
	removed := recoveryReadyBinding(t, state, "cmd_promote_removed")
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET binding_state='removed' WHERE id=?`, removed.ID); err != nil {
		t.Fatal(err)
	}
	// A handed-back failed enrollment keeps no locator; an unavailable
	// conversation cannot be resumed. Recovery refuses both.
	handedBack := recoveryReadyBinding(t, state, "cmd_promote_handed_back")
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET binding_state='failed',native_locator=NULL WHERE id=?`, handedBack.ID); err != nil {
		t.Fatal(err)
	}
	unavailable := recoveryReadyBinding(t, state, "cmd_promote_unavailable")
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET conversation_state='unavailable' WHERE id=?`, unavailable.ID); err != nil {
		t.Fatal(err)
	}
	staleOwner := recoveryReadyBinding(t, state, "cmd_promote_stale")
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET control_owner=json_set(control_owner,'$.enablement_revision',6) WHERE id=?`, staleOwner.ID); err != nil {
		t.Fatal(err)
	}

	// A counted server stop clears intent; running keeps it under the new
	// count only because it is restamped below like the others would be.
	counted := recoveryServiceContext
	counted.IntentionalStopCount++
	if err := state.SuppressMismatchedRecovery(ctx, counted); err != nil {
		t.Fatal(err)
	}
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET desired_running=1,intentional_stop_count=? WHERE id=?`,
		counted.IntentionalStopCount, running.ID); err != nil {
		t.Fatal(err)
	}
	runningBefore, _ := state.Get(ctx, running.ID)

	promoted, err := state.PromoteForServerStart(ctx, counted)
	if err != nil || promoted != 1 {
		t.Fatalf("promoted=%d err=%v", promoted, err)
	}
	stoppedAfter, _ := state.Get(ctx, stopped.ID)
	if !stoppedAfter.DesiredRunning || stoppedAfter.RecoveryAttemptConsumed || stoppedAfter.IntentionalStopCount != counted.IntentionalStopCount ||
		stoppedAfter.ServiceID != counted.ServiceID || stoppedAfter.EnablementRevision != counted.EnablementRevision {
		t.Fatalf("stopped binding was not promoted with the current context: %+v", stoppedAfter)
	}
	if err := state.SuppressMismatchedRecovery(ctx, counted); err != nil {
		t.Fatal(err)
	}
	candidates, err := state.ListRecoveryCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, candidate := range candidates {
		found = found || candidate.ID == stopped.ID
	}
	if !found {
		t.Fatalf("promoted binding is not a recovery candidate: %+v", candidates)
	}
	if _, _, _, err := state.Reserve(ctx, MutationRequest{
		CommandID: "cmd_manager_recovery_promoted", InputDigest: digest("manager-recovery-promoted"), BindingID: stopped.ID,
		Operation: "controller.acquire", ExpectedRevision: stoppedAfter.Revision, Origin: JournalOriginManagerRecovery,
		SourceAcquisitionID: stoppedAfter.DesiredSourceAcquisitionID, ServiceContext: &counted,
	}); err != nil {
		t.Fatalf("recovery refused a promoted binding: %v", err)
	}
	if runningAfter, _ := state.Get(ctx, running.ID); runningAfter.Revision != runningBefore.Revision || !runningAfter.DesiredRunning {
		t.Fatalf("a binding with running intent was rewritten: %+v", runningAfter)
	}
	for name, id := range map[string]string{"paused": paused.ID, "removed": removed.ID, "stale owner": staleOwner.ID,
		"handed back": handedBack.ID, "unavailable conversation": unavailable.ID} {
		if binding, _ := state.Get(ctx, id); binding.DesiredRunning {
			t.Fatalf("%s binding was promoted: %+v", name, binding)
		}
	}
}

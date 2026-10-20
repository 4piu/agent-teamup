package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestResumeRecoveryTokenBoundedForLongCommandID(t *testing.T) {
	commandID := "cmd_" + strings.Repeat("a", 128)
	token := ResumeRecoveryToken(commandID)
	if len(token) > 128 || token == ResumeRecoveryToken(commandID+"b") {
		t.Fatalf("recovery token is not bounded and command-specific: %q", token)
	}
}

func TestPauseIntentFenceReceiptAndExactResume(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	worker := managed(t, state, "cmd_pause_worker")
	request := MutationRequest{
		CommandID: "cmd_pause_action", InputDigest: digest("cmd_pause_action"),
		BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: worker.Revision,
	}
	intent, journal, replay, err := state.ReservePause(ctx, request)
	if err != nil || replay || journal.Terminal != "" || intent.PauseState != "fencing" || intent.ActiveCommandID != request.CommandID {
		t.Fatalf("pause intent=%+v journal=%+v replay=%v err=%v", intent, journal, replay, err)
	}
	if _, _, _, err = state.ReservePause(ctx, MutationRequest{CommandID: "cmd_second_pause", InputDigest: digest("cmd_second_pause"), BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: intent.Revision}); !errors.Is(err, ErrReserved) {
		t.Fatalf("concurrent pause should be fenced: %v", err)
	}
	intent, err = state.SetPauseFenceExpectation(ctx, request.CommandID, 7)
	if err != nil || intent.PauseFenceExpectedRevision != 7 {
		t.Fatalf("fence expectation=%+v %v", intent, err)
	}
	if _, err = state.SetPauseFenceExpectation(ctx, request.CommandID, 8); !errors.Is(err, ErrRevision) {
		t.Fatalf("fence expectation changed after first effect boundary: %v", err)
	}
	pausing, err := state.ConfirmPauseFence(ctx, request.CommandID, 8)
	if err != nil || pausing.PauseState != "pausing" || pausing.ActiveCommandID != "" || pausing.PauseFenceRevision != 8 {
		t.Fatalf("confirmed pause=%+v %v", pausing, err)
	}
	journal, _, err = state.Journal(ctx, request.CommandID)
	if err != nil || journal.Terminal != "succeeded" || !journal.ReportPending || len(journal.Result) == 0 {
		t.Fatalf("prompt pause receipt=%+v %v", journal, err)
	}
	if _, _, _, err = state.Reserve(ctx, MutationRequest{CommandID: "cmd_configure_while_pausing", InputDigest: digest("cmd_configure_while_pausing"), BindingID: worker.ID, Operation: "controller.release", ExpectedRevision: pausing.Revision}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("general mutation while pausing: %v", err)
	}
	paused, err := state.FinishPauseRelease(ctx, worker.ID, pausing.Revision)
	if err != nil || paused.PauseState != "paused" || paused.ControllerState != "none" || paused.NativeLocator != worker.NativeLocator || paused.MemberID != worker.MemberID {
		t.Fatalf("paused binding=%+v %v", paused, err)
	}
	acquire := MutationRequest{CommandID: "cmd_resume_action", InputDigest: digest("cmd_resume_action"), BindingID: worker.ID, Operation: "controller.acquire", ExpectedRevision: paused.Revision}
	resuming, _, _, err := state.Reserve(ctx, acquire)
	if err != nil || resuming.PauseState != "resuming" || resuming.ControllerState != "starting" {
		t.Fatalf("resume reservation=%+v %v", resuming, err)
	}
	resuming, err = state.Complete(ctx, acquire.CommandID, "succeeded", Patch{})
	if err != nil || resuming.PauseState != "resuming" || resuming.ControllerState != "ready" {
		t.Fatalf("resume prepared=%+v %v", resuming, err)
	}
	journal, _, err = state.Journal(ctx, acquire.CommandID)
	if err != nil || journal.ReportPending || journal.Terminal != "" || journal.Phase != "resume_attached" {
		t.Fatalf("resume reported before core un-fence: %+v %v", journal, err)
	}
	ready, err := state.FinalizeResume(ctx, acquire.CommandID)
	if err != nil || ready.PauseState != "none" || ready.ControllerState != "ready" || ready.NativeLocator != worker.NativeLocator {
		t.Fatalf("final resumed binding=%+v %v", ready, err)
	}
	journal, _, err = state.Journal(ctx, acquire.CommandID)
	if err != nil || !journal.ReportPending || journal.Terminal != "succeeded" {
		t.Fatalf("resumed receipt=%+v %v", journal, err)
	}
}

func TestUnknownResumeMarkerBlocksLateFinalizeAndAcceptsRotatedRecoveryFence(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	worker := managed(t, state, "cmd_unknown_resume_worker")
	pause := MutationRequest{CommandID: "cmd_unknown_resume_pause", InputDigest: digest("cmd_unknown_resume_pause"), BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: worker.Revision}
	if _, _, _, err := state.ReservePause(ctx, pause); err != nil {
		t.Fatal(err)
	}
	if _, err := state.SetPauseFenceExpectation(ctx, pause.CommandID, 0); err != nil {
		t.Fatal(err)
	}
	pausing, err := state.ConfirmPauseFence(ctx, pause.CommandID, 1)
	if err != nil {
		t.Fatal(err)
	}
	paused, err := state.FinishPauseRelease(ctx, worker.ID, pausing.Revision)
	if err != nil {
		t.Fatal(err)
	}
	acquire := MutationRequest{CommandID: "cmd_unknown_resume_acquire", InputDigest: digest("cmd_unknown_resume_acquire"), BindingID: worker.ID, Operation: "controller.acquire", ExpectedRevision: paused.Revision}
	if _, _, _, err := state.Reserve(ctx, acquire); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, acquire.CommandID, "succeeded", Patch{}); err != nil {
		t.Fatal(err)
	}
	if err := state.MarkResumeCommandUnknown(ctx, acquire.CommandID, "release_unconfirmed", "core result unavailable"); err != nil {
		t.Fatal(err)
	}
	if _, err := state.FinalizeResume(ctx, acquire.CommandID); !errors.Is(err, ErrPhase) {
		t.Fatalf("stale finalize after durable unknown marker = %v", err)
	}
	listed, err := state.ListUncertainPreparedResumes(ctx)
	if err != nil || len(listed) != 1 || listed[0].CommandID != acquire.CommandID {
		t.Fatalf("uncertain recovery scan=%+v err=%v", listed, err)
	}
	recovered, err := state.MarkResumeRecovered(ctx, acquire.CommandID, ResumeRecoveryToken(acquire.CommandID), 2)
	if err != nil || recovered.PauseState != "error" || recovered.PauseFenceRevision != 2 {
		t.Fatalf("rotated recovery fence=%+v err=%v", recovered, err)
	}
	journal, _, err := state.Journal(ctx, acquire.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending || journal.Phase != "terminal" {
		t.Fatalf("unknown receipt changed after recovery=%+v err=%v", journal, err)
	}
}

func TestPauseCoreUncertaintyKeepsIntentForReconciliation(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	worker := managed(t, state, "cmd_pause_unknown_worker")
	request := MutationRequest{CommandID: "cmd_pause_unknown", InputDigest: digest("cmd_pause_unknown"), BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: worker.Revision}
	_, _, _, err := state.ReservePause(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = state.SetPauseFenceExpectation(ctx, request.CommandID, 0)
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := state.MarkPauseCommandUnknown(ctx, request.CommandID, "fence_unconfirmed", "core response lost")
	if err != nil || unknown.PauseState != "fencing" || unknown.ActiveCommandID != "" {
		t.Fatalf("unknown pause=%+v %v", unknown, err)
	}
	pausing, err := state.ConfirmPauseFence(ctx, request.CommandID, 1)
	if err != nil || pausing.PauseState != "pausing" {
		t.Fatalf("late fence confirmation=%+v %v", pausing, err)
	}
	journal, _, err := state.Journal(ctx, request.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending {
		t.Fatalf("late report should not become success: %+v %v", journal, err)
	}
}

func TestControllerExitBeforeFenceKeepsFenceIntent(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	worker := managed(t, state, "cmd_pause_exit_worker")
	request := MutationRequest{CommandID: "cmd_pause_exit", InputDigest: digest("cmd_pause_exit"), BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: worker.Revision}
	if _, _, _, err := state.ReservePause(ctx, request); err != nil {
		t.Fatal(err)
	}
	unknown, err := state.MarkPauseCommandUnknown(ctx, request.CommandID, "fence_unconfirmed", "core unavailable")
	if err != nil {
		t.Fatal(err)
	}
	lost, err := state.ReconcileUnexpectedControllerExit(ctx, worker.ID, unknown.Revision, EvidenceOwnedProcessAbsent)
	if err != nil || lost.PauseState != "fencing" || lost.TurnState != "unknown" {
		t.Fatalf("lost controller=%+v %v", lost, err)
	}
	if _, err = state.SetPauseFenceExpectation(ctx, request.CommandID, 0); err != nil {
		t.Fatal(err)
	}
	confirmed, err := state.ConfirmPauseFence(ctx, request.CommandID, 1)
	if err != nil || confirmed.PauseState != "pausing" {
		t.Fatalf("late fence=%+v %v", confirmed, err)
	}
	failed, err := state.MarkPauseError(ctx, worker.ID, confirmed.Revision, "controller_exited", "task outcome unavailable")
	if err != nil || failed.PauseState != "error" || failed.PauseFenceRevision != 1 {
		t.Fatalf("fenced error=%+v %v", failed, err)
	}
}

// C-22: Pause admits a managed binding whose cached turn state is unknown (a failed turn leaves it so) when its
// controller is ready; the other safety preconditions still refuse.
func TestReservePauseAdmitsCachedUnknownTurnStateOnlyForAReadyManagedController(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	for _, test := range []struct {
		name       string
		controller string
		admitted   bool
	}{{"ready controller", "ready", true}, {"controller absent", "none", false}, {"controller unknown", "unknown", false}, {"controller stopping", "stopping", false}} {
		worker := managed(t, state, "cmd_unknown_turn_"+strings.ReplaceAll(test.name, " ", "_"))
		if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET turn_state='unknown', controller_state=? WHERE id=?`, test.controller, worker.ID); err != nil {
			t.Fatal(err)
		}
		current, err := state.Get(ctx, worker.ID)
		if err != nil {
			t.Fatal(err)
		}
		request := MutationRequest{CommandID: "cmd_pause_" + worker.ID, InputDigest: digest("pause-" + worker.ID), BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: current.Revision}
		intent, _, _, err := state.ReservePause(ctx, request)
		if test.admitted && (err != nil || intent.PauseState != "fencing") {
			t.Fatalf("%s: not admitted: %+v %v", test.name, intent, err)
		}
		if !test.admitted && !errors.Is(err, ErrUnsafeState) {
			t.Fatalf("%s: refusal = %v", test.name, err)
		}
	}
}

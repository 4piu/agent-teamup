package store

import (
	"context"
	"testing"
)

func TestReserveStopTaskAdvancesObservationFenceAndPreservesReplayIdentity(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	worker := managed(t, state, "cmd_stop_observation_worker")
	pause := MutationRequest{
		CommandID: "cmd_stop_observation_pause", InputDigest: digest("stop-observation-pause"),
		BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: worker.Revision,
	}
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
	request := MutationRequest{
		CommandID: "cmd_stop_observation_action", InputDigest: digest("stop-observation-action"),
		BindingID: worker.ID, Operation: "controller.stop-task", ExpectedRevision: pausing.Revision,
	}
	reserved, journal, replay, err := state.ReserveStopTask(ctx, request)
	if err != nil || replay {
		t.Fatalf("reserve=%+v journal=%+v replay=%t err=%v", reserved, journal, replay, err)
	}
	if reserved.Revision != pausing.Revision+1 || reserved.ActiveCommandID != request.CommandID || journal.TargetRevision != pausing.Revision {
		t.Fatalf("reservation did not separate replay identity from observation fence: before=%+v reserved=%+v journal=%+v", pausing, reserved, journal)
	}
	if _, err := state.ReconcileLiveObservation(ctx, worker.ID, pausing.Revision, "unknown", nil); err != ErrRevision {
		t.Fatalf("pre-reservation observation was accepted: %v", err)
	}
	replayedBinding, replayedJournal, replay, err := state.ReserveStopTask(ctx, request)
	if err != nil || !replay || replayedBinding.Revision != reserved.Revision || replayedJournal.TargetRevision != request.ExpectedRevision {
		t.Fatalf("replay binding=%+v journal=%+v replay=%t err=%v", replayedBinding, replayedJournal, replay, err)
	}
	failed, err := state.CompleteStopTask(ctx, request.CommandID, "failed", "turn_active", "fixture definite no effect")
	if err != nil || failed.Revision != reserved.Revision || failed.ActiveCommandID != "" {
		t.Fatalf("failed completion changed observation fence: binding=%+v err=%v", failed, err)
	}
}

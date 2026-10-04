package manager

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
)

type failingPausePlane struct {
	CodexControlPlane
	mu    sync.Mutex
	fail  bool
	calls int
}

func (plane *failingPausePlane) Close() error {
	plane.mu.Lock()
	defer plane.mu.Unlock()
	plane.calls++
	if plane.fail {
		return errors.New("temporary connector cleanup failure")
	}
	return plane.CodexControlPlane.Close()
}

func TestPauseExitMonitorPreservesFailedConnectorCleanupForRetry(t *testing.T) {
	ctx := context.Background()
	manager, state, controller, _, created := pausingCodexTask(t)
	manager.mu.Lock()
	control := manager.controls[created.BindingID]
	plane := &failingPausePlane{CodexControlPlane: control.plane, fail: true}
	control.plane = plane
	manager.mu.Unlock()
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.mu.Unlock()
	manager.reconcilePauses(ctx)
	failed, _ := state.Get(ctx, created.BindingID)
	if failed.PauseState != "error" || !channelClosed(controller.Done()) {
		t.Fatalf("connector failure was ignored: %+v", failed)
	}
	// Force the native exit monitor to run after Pause has restored the handle.
	manager.observeControllerExit(created.BindingID, control)
	manager.mu.Lock()
	retained := manager.controls[created.BindingID] == control
	manager.mu.Unlock()
	if !retained {
		t.Fatal("exit monitor discarded retryable connector cleanup")
	}
	manager.reconcilePauses(ctx)
	failed, _ = state.Get(ctx, created.BindingID)
	if failed.PauseState != "error" {
		t.Fatalf("failed connector cleanup allowed Resume: %+v", failed)
	}
	plane.mu.Lock()
	plane.fail = false
	plane.mu.Unlock()
	manager.reconcilePauses(ctx)
	paused, _ := state.Get(ctx, created.BindingID)
	if paused.PauseState != "paused" || paused.ControllerState != "none" {
		t.Fatalf("fixed connector could not finish cleanup: %+v", paused)
	}
}

func TestPauseErrorRetriesSafeReleaseAndExplicitSameIDResume(t *testing.T) {
	ctx := context.Background()
	manager, state, controller, fences, created := pausingCodexTask(t)
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.closeErr = errors.New("temporary close failure")
	controller.mu.Unlock()
	manager.reconcilePauses(ctx)
	failed, err := state.Get(ctx, created.BindingID)
	if err != nil || failed.PauseState != "error" || !manager.pauseControllerReady(failed) {
		t.Fatalf("failed close lost retained controller: %+v err=%v", failed, err)
	}
	oldFence := fences.fence
	controller.mu.Lock()
	controller.closeErr = nil
	controller.readStatus = "active"
	controller.readTurns = []codex.Turn{{ID: nativeTurn, Status: "inProgress"}}
	closeCalls := controller.closed
	controller.mu.Unlock()
	manager.reconcilePauses(ctx)
	manager.reconcilePauses(ctx)
	continued, err := state.Get(ctx, created.BindingID)
	controller.mu.Lock()
	stillAlive := controller.closed == closeCalls
	controller.mu.Unlock()
	if err != nil || continued.PauseState != "pausing" || !stillAlive || fences.fence != oldFence || continued.LastFailure == nil {
		t.Fatalf("repair interrupted task or lost fence/error: %+v err=%v", continued, err)
	}
	stopped := successfulProjection(t, manager.Mutate(ctx, stopRequest(continued.Projection())))
	if stopped.PauseState != "pausing" {
		t.Fatalf("separate Stop lost Pause intent: %+v", stopped)
	}
	manager.reconcilePauses(ctx)
	paused, err := state.Get(ctx, created.BindingID)
	if err != nil || paused.PauseState != "paused" || paused.PendingOwnerRelease != nil || fences.fence != oldFence {
		t.Fatalf("safe release failed: %+v err=%v", paused, err)
	}
	ready := successfulProjection(t, manager.Mutate(ctx, MutationRequest{
		CommandID: "cmd_pause_error_resume", InputDigest: testDigest("pause-error-resume"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: paused.ID, ExpectedRevision: paused.Revision},
	}))
	if ready.PauseState != "none" || ready.NativeConversationID == nil || created.NativeConversationID == nil ||
		*ready.NativeConversationID != *created.NativeConversationID || ready.MemberID == nil || *ready.MemberID != *created.MemberID || fences.fence.State != "released" {
		t.Fatalf("resume changed native identity: %+v", ready)
	}
}

func TestPauseErrorAfterRestartWaitsForExactProcessAndOwnershipHandback(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := nativeManagerFixture(t)
	manager.processObserver = processObserverFixture(t)
	var groupAlive atomic.Bool
	groupAlive.Store(true)
	manager.processObserver.GroupExists = func(int) (bool, error) { return groupAlive.Load(), nil }
	manager.runtime = processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand}
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("pause-process-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	current, _ := state.Get(ctx, created.BindingID)
	successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_pause_process", InputDigest: testDigest("pause-process"), Operation: "controller.pause", Input: operations.MutationInput{BindingID: current.ID, ExpectedRevision: current.Revision}}))
	manager.mu.Lock()
	delete(manager.controls, created.BindingID)
	manager.mu.Unlock()
	_ = runtime.controllers[0].Close(ctx)
	if err := manager.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	oldFence := fences.fence
	manager.reconcilePauses(ctx)
	failed, _ := state.Get(ctx, created.BindingID)
	if failed.PauseState != "error" || failed.ControllerState != "unknown" {
		t.Fatalf("living process was assumed absent: %+v", failed)
	}
	// The old PID has been reused, but a member of its original group remains.
	writeControllerStat(t, manager.processObserver, 901)
	manager.reconcilePauses(ctx)
	failed, _ = state.Get(ctx, created.BindingID)
	if failed.PauseState != "error" || fences.fence != oldFence {
		t.Fatalf("surviving process group lost fence: %+v", failed)
	}
	groupAlive.Store(false)
	owners := manager.owners.(*fakeControlOwnerClient)
	owners.mu.Lock()
	owners.releaseErr = errors.New("core handback response lost")
	owners.mu.Unlock()
	manager.reconcilePauses(ctx)
	failed, _ = state.Get(ctx, created.BindingID)
	if failed.PauseState != "error" || failed.PendingOwnerRelease == nil {
		t.Fatalf("unconfirmed handback allowed acquire: %+v", failed)
	}
	owners.mu.Lock()
	owners.releaseErr = nil
	owners.mu.Unlock()
	manager.reconcilePauses(ctx)
	paused, _ := state.Get(ctx, created.BindingID)
	if paused.PauseState != "paused" || paused.ControllerState != "none" || paused.PendingOwnerRelease != nil ||
		paused.NativeLocator != failed.NativeLocator || paused.MemberID != failed.MemberID || fences.fence != oldFence {
		t.Fatalf("verified absence did not finish Pause: %+v", paused)
	}
}

func TestPauseErrorWithoutControllerOrProcessProofRemainsFenced(t *testing.T) {
	ctx := context.Background()
	manager, state, controller, fences, created := pausingCodexTask(t)
	manager.mu.Lock()
	delete(manager.controls, created.BindingID)
	manager.mu.Unlock()
	_ = controller.Close(ctx)
	if err := manager.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	manager.reconcilePauses(ctx)
	current, _ := state.Get(ctx, created.BindingID)
	if current.PauseState != "error" || fences.fence.State != "fenced" {
		t.Fatalf("missing proof was treated as absence: %+v", current)
	}
}

func TestRecoveredUnknownResumeReturnsToPausedWithoutLateSuccess(t *testing.T) {
	ctx := context.Background()
	manager, state, controller, fences, created := pausingCodexTask(t)
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.mu.Unlock()
	manager.reconcilePauses(ctx)
	paused, _ := state.Get(ctx, created.BindingID)
	fences.delayReleaseEffect = true
	request := MutationRequest{CommandID: "cmd_error_unknown_resume", InputDigest: testDigest("error-unknown-resume"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: paused.ID, ExpectedRevision: paused.Revision}}
	outcome := manager.Mutate(ctx, request)
	if outcome.Terminal != "outcome_unknown" {
		t.Fatalf("expected unknown release: %+v", outcome)
	}
	manager.reconcilePauses(ctx) // Rotated core fence, original command stays unknown.
	failed, _ := state.Get(ctx, created.BindingID)
	if failed.PauseState != "error" {
		t.Fatalf("recovery barrier missing: %+v", failed)
	}
	barrier := fences.fence
	// Delayed original release must fail against the rotated barrier.
	fences.delayReleaseEffect = false
	if _, err := fences.ReleaseDeliveries(ctx, failed.MemberID, fences.delayedRevision, fences.delayedToken); err == nil {
		t.Fatal("old release bypassed recovery barrier")
	}
	manager.reconcilePauses(ctx)
	manager.reconcilePauses(ctx)
	finished, _ := state.Get(ctx, created.BindingID)
	journal, _, err := state.Journal(ctx, request.CommandID)
	if err != nil || finished.PauseState != "paused" || fences.fence != barrier || journal.Terminal != "outcome_unknown" || journal.ReportPending {
		t.Fatalf("repair manufactured success or delivery: binding=%+v journal=%+v err=%v", finished, journal, err)
	}
	if replay := manager.Mutate(ctx, request); replay.Terminal != "outcome_unknown" {
		t.Fatalf("old Resume changed after repair: %+v", replay)
	}
}

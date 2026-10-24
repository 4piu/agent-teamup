package manager

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/cursoracp"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// PauseFenceClient is the current manager service session's narrow core
// delivery fence surface. It has no authority over BYOC or other services.
type PauseFenceClient interface {
	DeliveryFence(context.Context, string) (teamup.DeliveryFence, error)
	FenceDeliveries(context.Context, string, int64, string) (teamup.DeliveryFence, error)
	ReleaseDeliveries(context.Context, string, int64, string) (teamup.DeliveryFence, error)
	RecoverDeliveries(context.Context, string, int64, string, string) (teamup.DeliveryFence, error)
}

var errPauseControllerAbsent = errors.New("managed controller is absent")

func (manager *NativeManager) SetPauseFenceClient(client PauseFenceClient) {
	manager.fences = client
}

func (manager *NativeManager) finishPausedAcquire(ctx context.Context, commandID, bindingID string) service.Outcome {
	binding, err := manager.store.Get(ctx, bindingID)
	if err != nil {
		return storeFailure(err)
	}
	if binding.PauseState == "none" {
		journal, found, err := manager.store.Journal(ctx, commandID)
		if err != nil || !found {
			return failure("internal_error", "the recorded resume result could not be read")
		}
		return manager.replayBinding(binding, journal, journal.InputDigest, "controller.acquire", bindingID)
	}
	if binding.PauseState != "resuming" || manager.fences == nil {
		return failure("state_unknown", "the paused worker has not completed an exact resume")
	}
	if binding.ControllerState != "ready" || binding.AttachmentState != "online" || !manager.pauseControllerReady(binding) {
		outcome := manager.reportResumeUnknown(ctx, commandID, "controller_unconfirmed", "the exact controller was lost; delivery admission is being reconciled")
		if outcome.Fatal != nil {
			return outcome
		}
		_ = manager.reconcilePreparedResume(ctx, binding, commandID)
		return outcome
	}
	current, err := manager.fences.DeliveryFence(ctx, binding.MemberID)
	if err == nil && current.State == "fenced" && current.OperationToken == binding.PauseToken &&
		current.Revision == binding.PauseFenceRevision {
		released, releaseErr := manager.fences.ReleaseDeliveries(ctx, binding.MemberID, binding.PauseFenceRevision, binding.PauseToken)
		if releaseErr != nil {
			// A lost response may hide a committed release. Inspect once before
			// classifying the result as uncertain.
			current, err = manager.fences.DeliveryFence(ctx, binding.MemberID)
		} else {
			current = released
		}
	}
	if err != nil || current.State != "released" || current.OperationToken != binding.PauseToken ||
		current.Revision != binding.PauseFenceRevision+1 {
		// An old-fenced GET is not proof of no effect: the Release POST may
		// still commit later. The durable unknown marker enables a recovery
		// barrier to invalidate any such delayed request.
		return manager.reportResumeUnknown(ctx, commandID, "fence_release_unconfirmed", "exact controller attached but delivery fence release is unconfirmed; reconciliation will restore the fence")
	}
	persistCtx, cancel := persistenceContext(ctx)
	done, err := manager.store.FinalizeResume(persistCtx, commandID)
	cancel()
	if err != nil {
		// Persist a terminal unknown decision before attempting recovery.
		// FinalizeResume rejects that marker transactionally, preventing an
		// old replay from turning this command into late success.
		outcome := manager.reportResumeUnknown(ctx, commandID, "resume_finalize_failed", "delivery release was confirmed, but the manager could not persist exact resume; reconciliation will restore the fence")
		if outcome.Fatal != nil {
			return outcome
		}
		_ = manager.reconcilePreparedResume(ctx, binding, commandID)
		return outcome
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) reportResumeUnknown(ctx context.Context, commandID, code, summary string) service.Outcome {
	persistCtx, cancel := persistenceContext(ctx)
	err := manager.store.MarkResumeCommandUnknown(persistCtx, commandID, code, summary)
	cancel()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "outcome_unknown", Code: code, Summary: summary}
}

// reconcilePreparedResume handles the cross-store crash window after the
// original command is durably outcome_unknown. Core atomically rotates an old
// fence or re-fences a released successor, making any delayed old Release POST
// stale before the local binding is marked errored.
func (manager *NativeManager) reconcilePreparedResume(ctx context.Context, binding store.Binding, commandID string) error {
	if manager.fences == nil || binding.MemberID == "" || binding.PauseToken == "" || binding.PauseFenceRevision < 1 {
		return errors.New("prepared resume lacks delivery fence evidence")
	}
	journal, found, err := manager.store.Journal(ctx, commandID)
	if err != nil {
		return err
	}
	if !found || journal.Operation != "controller.acquire" || journal.BindingID != binding.ID ||
		journal.Phase != "resume_attached" || journal.Terminal != "outcome_unknown" {
		return errors.New("prepared resume requires a durable unknown decision before recovery")
	}
	recoveryToken := store.ResumeRecoveryToken(commandID)
	current, recoverErr := manager.fences.RecoverDeliveries(ctx, binding.MemberID, binding.PauseFenceRevision, binding.PauseToken, recoveryToken)
	if recoverErr != nil {
		// Only the recovery token confirms the barrier. Observing the old
		// fence, even repeatedly, cannot rule out a delayed Release POST.
		var readErr error
		current, readErr = manager.fences.DeliveryFence(ctx, binding.MemberID)
		if readErr != nil {
			return errors.Join(recoverErr, readErr)
		}
	}
	if current.State != "fenced" || current.OperationToken != recoveryToken ||
		(current.Revision != binding.PauseFenceRevision+1 && current.Revision != binding.PauseFenceRevision+2) {
		return errors.New("prepared resume recovery fence could not be confirmed")
	}
	_, err = manager.store.MarkResumeRecovered(ctx, commandID, recoveryToken, current.Revision)
	return err
}

func (manager *NativeManager) pauseControllerReady(binding store.Binding) bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	switch binding.AdapterID {
	case codex.AdapterID:
		control := manager.controls[binding.ID]
		return control != nil && control.threadID == binding.NativeLocator && !channelClosed(control.controller.Done())
	case claude.AdapterID:
		control := manager.claudeControls[binding.ID]
		return control != nil && control.controller.SessionID() == binding.NativeLocator && !channelClosed(control.controller.Done())
	case acp.AdapterID:
		control := manager.copilotControls[binding.ID]
		return control != nil && !channelClosed(control.controller.Done())
	case cursoracp.AdapterID:
		control := manager.cursorControls[binding.ID]
		return control != nil && !channelClosed(control.controller.Done())
	case managedopencode.AdapterID:
		control := manager.openCodeControls[binding.ID]
		return control != nil && !channelClosed(control.controller.Done())
	default:
		control := manager.candidateControls[binding.ID]
		return control != nil && control.descriptor.AdapterID == binding.AdapterID && !channelClosed(control.controller.Done())
	}
}

func (manager *NativeManager) pause(ctx context.Context, request MutationRequest) service.Outcome {
	if manager.fences == nil {
		return failure("plugin_unavailable", "the managed delivery fence is unavailable")
	}
	binding, err := manager.store.Get(ctx, request.Input.BindingID)
	if err != nil {
		return storeFailure(err)
	}
	// Pause is enabled only where the adapter supplies an exact managed-delivery
	// drain acknowledgement and a post-drain native idle observation.
	if binding.AdapterID != codex.AdapterID && binding.AdapterID != claude.AdapterID && binding.AdapterID != managedopencode.AdapterID {
		return failure("unsupported_operation", "Pause requires connector drain evidence; this managed harness does not provide it yet")
	}
	binding, journal, replay, err := manager.store.ReservePause(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision,
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	manager.recordControl(ctx, binding.ID, turnlog.ControlPause, "requested")
	fenced, err := manager.ensurePauseFence(ctx, binding)
	if err != nil {
		persistCtx, cancel := persistenceContext(ctx)
		_, persistErr := manager.store.MarkPauseCommandUnknown(persistCtx, request.CommandID, "fence_unconfirmed", "the delivery fence could not be confirmed; Pause reconciliation will continue")
		cancel()
		if persistErr != nil {
			return terminalPersistenceFailure(persistErr)
		}
		return service.Outcome{Terminal: "outcome_unknown", Code: "fence_unconfirmed", Summary: "the delivery fence could not be confirmed; Pause reconciliation will continue"}
	}
	persistCtx, cancel := persistenceContext(ctx)
	done, err := manager.store.ConfirmPauseFence(persistCtx, request.CommandID, fenced.Revision)
	cancel()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

// ensurePauseFence first inspects the core state. A lost POST response can be
// retried only with the persisted expected revision and same operation token.
func (manager *NativeManager) ensurePauseFence(ctx context.Context, binding store.Binding) (teamup.DeliveryFence, error) {
	if manager.fences == nil {
		return teamup.DeliveryFence{}, errors.New("delivery fence client unavailable")
	}
	current, err := manager.fences.DeliveryFence(ctx, binding.MemberID)
	if err != nil {
		return teamup.DeliveryFence{}, err
	}
	if current.State == "fenced" {
		if current.OperationToken == binding.PauseToken && binding.PauseFenceExpectedRevision >= 0 &&
			current.Revision == binding.PauseFenceExpectedRevision+1 {
			return current, nil
		}
		return teamup.DeliveryFence{}, errors.New("member has a different delivery fence")
	}
	if binding.PauseFenceExpectedRevision < 0 {
		binding, err = manager.store.SetPauseFenceExpectation(ctx, binding.PauseCommandID, current.Revision)
		if err != nil {
			return teamup.DeliveryFence{}, err
		}
	}
	if current.Revision != binding.PauseFenceExpectedRevision {
		return teamup.DeliveryFence{}, errors.New("member delivery fence revision changed")
	}
	fenced, postErr := manager.fences.FenceDeliveries(ctx, binding.MemberID, binding.PauseFenceExpectedRevision, binding.PauseToken)
	if postErr == nil && fenced.State == "fenced" && fenced.OperationToken == binding.PauseToken &&
		fenced.Revision == binding.PauseFenceExpectedRevision+1 {
		return fenced, nil
	}
	// One read resolves an ambiguous response without submitting a second effect.
	current, readErr := manager.fences.DeliveryFence(ctx, binding.MemberID)
	if readErr == nil && current.State == "fenced" && current.OperationToken == binding.PauseToken &&
		current.Revision == binding.PauseFenceExpectedRevision+1 {
		return current, nil
	}
	if postErr != nil {
		return teamup.DeliveryFence{}, postErr
	}
	return teamup.DeliveryFence{}, errors.New("delivery fence was not confirmed")
}

// RunPauseReconciler maintains unfinished pause intents after the prompt
// receipt. One native observation is bounded, but the task itself has no
// arbitrary lifetime limit.
func (manager *NativeManager) RunPauseReconciler(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	defer manager.pauseWait.Wait()
	for {
		manager.reconcileNativeProcesses(ctx)
		manager.reconcileControlCleanup(ctx)
		manager.reconcilePausesWith(ctx, func(bindingID string, run func()) {
			manager.mu.Lock()
			if manager.pauseInFlight == nil {
				manager.pauseInFlight = make(map[string]bool)
			}
			if manager.pauseInFlight[bindingID] || ctx.Err() != nil {
				manager.mu.Unlock()
				return
			}
			manager.pauseInFlight[bindingID] = true
			manager.pauseWait.Add(1)
			manager.mu.Unlock()
			go func() {
				defer manager.pauseWait.Done()
				defer func() {
					manager.mu.Lock()
					delete(manager.pauseInFlight, bindingID)
					manager.mu.Unlock()
				}()
				run()
			}()
		})
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (manager *NativeManager) reconcilePauses(ctx context.Context) {
	manager.reconcilePausesWith(ctx, func(_ string, run func()) { run() })
}

func (manager *NativeManager) reconcilePausesWith(ctx context.Context, dispatch func(string, func())) {
	intents, err := manager.store.ListPauseIntents(ctx)
	if err != nil {
		return
	}
	for _, binding := range intents {
		if ctx.Err() != nil {
			return
		}
		dispatch(binding.ID, func() {
			switch binding.PauseState {
			case "fencing":
				if binding.ActiveCommandID != "" {
					return
				}
				fenced, err := manager.ensurePauseFence(ctx, binding)
				if err != nil {
					return
				}
				persistCtx, cancel := persistenceContext(ctx)
				_, _ = manager.store.ConfirmPauseFence(persistCtx, binding.PauseCommandID, fenced.Revision)
				cancel()
			case "pausing":
				manager.finishPauseWhenIdle(ctx, binding)
			case "error":
				manager.reconcilePauseError(ctx, binding.ID)
			}
		})
	}
	prepared, err := manager.store.ListUncertainPreparedResumes(ctx)
	if err != nil {
		return
	}
	for _, journal := range prepared {
		if ctx.Err() != nil {
			return
		}
		binding, err := manager.store.Get(ctx, journal.BindingID)
		if err == nil && binding.PauseState == "resuming" {
			dispatch(binding.ID, func() { _ = manager.reconcilePreparedResume(ctx, binding, journal.CommandID) })
		}
	}
}

func (manager *NativeManager) reconcilePauseError(ctx context.Context, bindingID string) {
	unlock, err := manager.lockPauseAction(ctx, bindingID)
	if err != nil {
		return
	}
	defer unlock()
	binding, err := manager.store.Get(ctx, bindingID)
	if err != nil || binding.PauseState != "error" || binding.ActiveCommandID != "" || manager.fences == nil ||
		(binding.AdapterID != codex.AdapterID && binding.AdapterID != claude.AdapterID && binding.AdapterID != managedopencode.AdapterID) {
		return
	}
	fence, err := manager.fences.DeliveryFence(ctx, binding.MemberID)
	if err != nil || fence.State != "fenced" || fence.OperationToken != binding.PauseToken ||
		fence.Revision != binding.PauseFenceRevision || fence.Revision < 1 {
		return
	}
	if manager.pauseControllerReady(binding) {
		// Continue the ordinary idle/drain workflow on the next pass. It also
		// leaves Stop task available while a live task finishes.
		_, _ = manager.store.RetryPauseRelease(ctx, binding.ID, binding.Revision, fence.Revision)
		return
	}
	if !manager.cleanupExitedPauseControl(ctx, binding) {
		return
	}
	current, err := manager.store.Get(ctx, binding.ID)
	if err != nil || current.PauseState != "error" || current.ActiveCommandID != "" ||
		current.PendingControlClaim != nil || current.PendingOwnerRelease != nil ||
		(current.ControlOwner != nil && current.ControlOwner.ControlMode == "managed") {
		return
	}
	continued, err := manager.store.RetryPauseRelease(ctx, current.ID, current.Revision, fence.Revision)
	if err == nil {
		_, _ = manager.store.FinishPauseRelease(ctx, continued.ID, continued.Revision)
	}
}

// cleanupExitedPauseControl uses the current acquisition's durable process
// evidence, or an exact retained controller's Done signal for an in-process
// implementation. A missing handle alone never proves ownership release.
func (manager *NativeManager) cleanupExitedPauseControl(ctx context.Context, binding store.Binding) bool {
	manager.mu.Lock()
	codexControl := manager.controls[binding.ID]
	claudeControl := manager.claudeControls[binding.ID]
	openCodeControl := manager.openCodeControls[binding.ID]
	manager.mu.Unlock()
	var captured *store.ControlRelease
	var closePlane func() error
	var remove func()
	switch binding.AdapterID {
	case codex.AdapterID:
		if codexControl != nil {
			if codexControl.threadID != binding.NativeLocator || !channelClosed(codexControl.controller.Done()) {
				return false
			}
			captured, closePlane = codexControl.owner, codexControl.plane.Close
			remove = func() {
				manager.mu.Lock()
				defer manager.mu.Unlock()
				if manager.controls[binding.ID] == codexControl {
					delete(manager.controls, binding.ID)
					delete(manager.pauseDrained, binding.ID)
				}
			}
		}
	case claude.AdapterID:
		if claudeControl != nil {
			if claudeControl.controller.SessionID() != binding.NativeLocator || !channelClosed(claudeControl.controller.Done()) {
				return false
			}
			captured, closePlane = claudeControl.owner, claudeControl.plane.Close
			remove = func() {
				manager.mu.Lock()
				defer manager.mu.Unlock()
				if manager.claudeControls[binding.ID] == claudeControl {
					delete(manager.claudeControls, binding.ID)
					delete(manager.pauseDrained, binding.ID)
				}
			}
		}
	case managedopencode.AdapterID:
		if openCodeControl != nil {
			if !channelClosed(openCodeControl.controller.Done()) {
				return false
			}
			captured = openCodeControl.owner
			remove = func() {
				manager.mu.Lock()
				defer manager.mu.Unlock()
				if manager.openCodeControls[binding.ID] == openCodeControl {
					delete(manager.openCodeControls, binding.ID)
					delete(manager.pauseDrained, binding.ID)
				}
			}
		}
	}
	record, recorded, err := manager.store.NativeProcess(ctx, binding.ID)
	if err != nil || (!recorded && closePlane == nil) {
		return false
	}
	if recorded {
		if (captured != nil && captured.Owner.AcquisitionID != record.AcquisitionID) ||
			(binding.ControlOwner != nil && binding.ControlOwner.ControlMode == "managed" && binding.ControlOwner.AcquisitionID != record.AcquisitionID) ||
			(binding.PendingControlClaim != nil && binding.PendingControlClaim.AcquisitionID != record.AcquisitionID) {
			return false
		}
		if !record.Exited {
			absent, observeErr := manager.processObserver.Absent(record.Identity)
			if observeErr != nil || !absent {
				return false
			}
			if manager.store.MarkNativeProcessExited(ctx, binding.ID, record.AcquisitionID) != nil {
				return false
			}
		}
	}
	if closePlane != nil {
		if closePlane() != nil {
			return false
		}
	}
	if remove != nil {
		remove()
	}
	if captured == nil && binding.ControlOwner != nil && binding.ControlOwner.ControlMode == "managed" {
		captured = &store.ControlRelease{MemberID: binding.MemberID, Owner: *binding.ControlOwner}
	}
	manager.ownershipAfterVerifiedExit(binding.ID, record.CommandID, captured)
	manager.reconcileControlCleanup(ctx)
	return true
}

func (manager *NativeManager) finishPauseWhenIdle(ctx context.Context, binding store.Binding) {
	// Stop task owns a separate command while Pause is releasing in the
	// background. Serialize its exact native read/interrupt with this drain.
	unlock, lockErr := manager.lockPauseAction(ctx, binding.ID)
	if lockErr != nil {
		return
	}
	defer unlock()
	current, readErr := manager.store.Get(ctx, binding.ID)
	if readErr != nil || current.PauseState != "pausing" || current.ActiveCommandID != "" {
		return
	}
	binding = current
	idle, err := manager.pauseNativeIdle(ctx, binding)
	if err != nil {
		// A read failure can be transient. The fence remains while the next
		// pass retries; a process-exit monitor records durable uncertainty.
		if errors.Is(err, errPauseControllerAbsent) {
			persistCtx, cancel := persistenceContext(ctx)
			current, readErr := manager.store.Get(persistCtx, binding.ID)
			if readErr == nil && current.PauseState == "pausing" {
				_, _ = manager.store.MarkPauseError(persistCtx, binding.ID, current.Revision, "controller_exited", "the managed controller was lost before task completion could be proven")
			}
			cancel()
		}
		return
	}
	if !idle {
		return
	}
	if err := manager.closePausedControl(ctx, binding); err != nil {
		// A direct native client can start a task after the first idle read.
		// Keep waiting if that task is now visibly active.
		if idle, readErr := manager.pauseNativeIdle(ctx, binding); readErr == nil && !idle {
			return
		}
		persistCtx, cancel := persistenceContext(ctx)
		current, readErr := manager.store.Get(persistCtx, binding.ID)
		if readErr == nil && current.PauseState == "pausing" {
			_, _ = manager.store.MarkPauseError(persistCtx, binding.ID, current.Revision, "state_unknown", fmt.Sprintf("the managed controller could not be safely released: %v", err))
		}
		cancel()
		return
	}
	persistCtx, cancel := persistenceContext(ctx)
	current, err = manager.store.Get(persistCtx, binding.ID)
	if err == nil && current.PauseState == "pausing" {
		if current.PendingControlClaim != nil || current.PendingOwnerRelease != nil ||
			(current.ControlOwner != nil && current.ControlOwner.ControlMode == "managed") {
			_, _ = manager.store.MarkPauseError(persistCtx, binding.ID, current.Revision, "ownership_release_unconfirmed", "the controller exited but its ownership handback remains unconfirmed")
		} else {
			_, _ = manager.store.FinishPauseRelease(persistCtx, binding.ID, current.Revision)
		}
	}
	cancel()
}

func (manager *NativeManager) pauseNativeIdle(ctx context.Context, binding store.Binding) (bool, error) {
	manager.mu.Lock()
	codexControl := manager.controls[binding.ID]
	claudeControl := manager.claudeControls[binding.ID]
	copilotControl := manager.copilotControls[binding.ID]
	cursorControl := manager.cursorControls[binding.ID]
	candidateControl := manager.candidateControls[binding.ID]
	openCodeControl := manager.openCodeControls[binding.ID]
	manager.mu.Unlock()
	readCtx, cancel := boundedContext(ctx, releaseStepTimeout)
	defer cancel()
	switch binding.AdapterID {
	case codex.AdapterID:
		if codexControl == nil {
			return false, errPauseControllerAbsent
		}
		if channelClosed(codexControl.controller.Done()) {
			return false, errPauseControllerAbsent
		}
		thread, err := codexControl.controller.Read(readCtx, binding.NativeLocator, false)
		if err != nil || thread.ID != binding.NativeLocator || channelClosed(codexControl.controller.Done()) {
			return false, errors.New("exact Codex task state unavailable")
		}
		switch thread.Status.Type {
		case "idle", "systemError":
			// A failed thread (native systemError) runs nothing: it is quiescent, so Pause can complete.
			return true, nil
		case "active":
			return false, nil
		default:
			return false, errors.New("Codex task state unknown")
		}
	case claude.AdapterID:
		if claudeControl == nil {
			return false, errPauseControllerAbsent
		}
		if channelClosed(claudeControl.controller.Done()) {
			return false, errPauseControllerAbsent
		}
		return claudeControl.controller.Idle(), nil
	case acp.AdapterID:
		if copilotControl == nil {
			return false, errPauseControllerAbsent
		}
		if channelClosed(copilotControl.controller.Done()) {
			return false, errPauseControllerAbsent
		}
		return copilotControl.controller.Idle(), nil
	case cursoracp.AdapterID:
		if cursorControl == nil {
			return false, errPauseControllerAbsent
		}
		if channelClosed(cursorControl.controller.Done()) {
			return false, errPauseControllerAbsent
		}
		return cursorControl.controller.Idle(), nil
	case managedopencode.AdapterID:
		if openCodeControl == nil {
			return false, errPauseControllerAbsent
		}
		if channelClosed(openCodeControl.controller.Done()) {
			return false, errPauseControllerAbsent
		}
		active, err := openCodeControl.controller.SessionActive(readCtx, binding.NativeLocator)
		if channelClosed(openCodeControl.controller.Done()) {
			return false, errors.New("OpenCode controller exited")
		}
		return !active, err
	default:
		if candidateControl == nil || candidateControl.descriptor.AdapterID != binding.AdapterID {
			return false, errPauseControllerAbsent
		}
		if channelClosed(candidateControl.controller.Done()) {
			return false, errPauseControllerAbsent
		}
		return candidateControl.controller.Idle(), nil
	}
}

func (manager *NativeManager) closePausedControl(ctx context.Context, binding store.Binding) error {
	manager.mu.Lock()
	codexControl := manager.controls[binding.ID]
	claudeControl := manager.claudeControls[binding.ID]
	copilotControl := manager.copilotControls[binding.ID]
	cursorControl := manager.cursorControls[binding.ID]
	candidateControl := manager.candidateControls[binding.ID]
	openCodeControl := manager.openCodeControls[binding.ID]
	manager.mu.Unlock()
	switch binding.AdapterID {
	case codex.AdapterID:
		if codexControl == nil {
			return errors.New("Codex controller absent")
		}
		manager.mu.Lock()
		alreadyDrained := manager.pauseDrained[binding.ID]
		manager.mu.Unlock()
		if !alreadyDrained {
			drainCtx, cancel := boundedContext(ctx, releaseStepTimeout)
			drained, err := codexControl.plane.Lifecycle().Drain(drainCtx)
			cancel()
			if err != nil {
				return fmt.Errorf("active peer drain acknowledgement lost: %w", err)
			}
			if !drained.Graceful && drained.Outcome != codexproxy.DrainOutcomeNoPeer {
				return errors.New("active peer drain was non-graceful")
			}
			manager.mu.Lock()
			manager.pauseDrained[binding.ID] = true
			manager.mu.Unlock()
		}
		idle, err := manager.pauseNativeIdle(ctx, binding)
		if err != nil || !idle {
			return errors.New("Codex task state after drain is not idle")
		}
		manager.mu.Lock()
		if manager.controls[binding.ID] != codexControl {
			manager.mu.Unlock()
			return errors.New("Codex control generation changed")
		}
		delete(manager.controls, binding.ID)
		manager.mu.Unlock()
		closeCtx, cancel := boundedContext(ctx, releaseStepTimeout)
		err = manager.closeCapturedNative(closeCtx, codexControl.controller, codexControl.owner, codexControl.exit)
		cancel()
		if err != nil {
			manager.mu.Lock()
			manager.controls[binding.ID] = codexControl
			manager.mu.Unlock()
			return err
		}
		if err := codexControl.plane.Close(); err != nil {
			manager.mu.Lock()
			manager.controls[binding.ID] = codexControl
			manager.mu.Unlock()
			return err
		}
		manager.mu.Lock()
		delete(manager.pauseDrained, binding.ID)
		manager.mu.Unlock()
		return nil
	case claude.AdapterID:
		if claudeControl == nil {
			return errors.New("Claude controller absent")
		}
		manager.mu.Lock()
		alreadyDrained := manager.pauseDrained[binding.ID]
		manager.mu.Unlock()
		if !alreadyDrained {
			drainCtx, cancel := boundedContext(ctx, releaseStepTimeout)
			drained, err := claudeControl.plane.Lifecycle().Drain(drainCtx)
			cancel()
			if err != nil || !drained.Graceful {
				return errors.New("Claude connector drain unconfirmed")
			}
			manager.mu.Lock()
			manager.pauseDrained[binding.ID] = true
			manager.mu.Unlock()
		}
		if !claudeControl.controller.Idle() {
			return errors.New("Claude native task is still active")
		}
		manager.mu.Lock()
		if manager.claudeControls[binding.ID] != claudeControl {
			manager.mu.Unlock()
			return errors.New("Claude control generation changed")
		}
		delete(manager.claudeControls, binding.ID)
		manager.mu.Unlock()
		closeCtx, cancel := boundedContext(ctx, releaseStepTimeout)
		err := manager.closeCapturedNative(closeCtx, claudeControl.controller, claudeControl.owner, claudeControl.exit)
		cancel()
		if err != nil {
			manager.mu.Lock()
			manager.claudeControls[binding.ID] = claudeControl
			manager.mu.Unlock()
			return err
		}
		if err := claudeControl.plane.Close(); err != nil {
			manager.mu.Lock()
			manager.claudeControls[binding.ID] = claudeControl
			manager.mu.Unlock()
			return err
		}
		manager.mu.Lock()
		delete(manager.pauseDrained, binding.ID)
		manager.mu.Unlock()
		return nil
	case acp.AdapterID:
		if copilotControl == nil {
			return errors.New("Copilot controller absent")
		}
		closeCtx, cancel := boundedContext(ctx, releaseStepTimeout)
		err := copilotControl.bridge.Close(closeCtx)
		cancel()
		if err != nil || !copilotControl.controller.Idle() {
			return errors.New("Copilot bridge drain or idle state unconfirmed")
		}
		manager.mu.Lock()
		if manager.copilotControls[binding.ID] != copilotControl {
			manager.mu.Unlock()
			return errors.New("Copilot control generation changed")
		}
		delete(manager.copilotControls, binding.ID)
		manager.mu.Unlock()
		closeCtx, cancel = boundedContext(ctx, releaseStepTimeout)
		err = manager.closeCapturedNative(closeCtx, copilotControl.controller, copilotControl.owner, copilotControl.exit)
		cancel()
		if err != nil {
			manager.mu.Lock()
			manager.copilotControls[binding.ID] = copilotControl
			manager.mu.Unlock()
		}
		return err
	case cursoracp.AdapterID:
		if cursorControl == nil {
			return errors.New("Cursor controller absent")
		}
		closeCtx, cancel := boundedContext(ctx, releaseStepTimeout)
		err := cursorControl.bridge.Close(closeCtx)
		cancel()
		if err != nil || !cursorControl.controller.Idle() {
			return errors.New("Cursor bridge drain or idle state unconfirmed")
		}
		manager.mu.Lock()
		if manager.cursorControls[binding.ID] != cursorControl {
			manager.mu.Unlock()
			return errors.New("Cursor control generation changed")
		}
		delete(manager.cursorControls, binding.ID)
		manager.mu.Unlock()
		closeCtx, cancel = boundedContext(ctx, releaseStepTimeout)
		err = manager.closeCapturedNative(closeCtx, cursorControl.controller, cursorControl.owner, cursorControl.exit)
		cancel()
		if err != nil {
			manager.mu.Lock()
			manager.cursorControls[binding.ID] = cursorControl
			manager.mu.Unlock()
		}
		return err
	case managedopencode.AdapterID:
		if openCodeControl == nil {
			return errors.New("OpenCode controller absent")
		}
		manager.mu.Lock()
		alreadyDrained := manager.pauseDrained[binding.ID]
		manager.mu.Unlock()
		if !alreadyDrained {
			drainCtx, cancel := boundedContext(ctx, releaseStepTimeout)
			err := openCodeControl.controller.DrainManaged(drainCtx, binding.NativeLocator)
			cancel()
			if err != nil {
				return fmt.Errorf("OpenCode managed delivery drain unconfirmed: %w", err)
			}
			manager.mu.Lock()
			manager.pauseDrained[binding.ID] = true
			manager.mu.Unlock()
		}
		idle, err := manager.pauseNativeIdle(ctx, binding)
		if err != nil || !idle {
			return errors.New("OpenCode task state is not idle")
		}
		manager.mu.Lock()
		if manager.openCodeControls[binding.ID] != openCodeControl {
			manager.mu.Unlock()
			return errors.New("OpenCode control generation changed")
		}
		delete(manager.openCodeControls, binding.ID)
		manager.mu.Unlock()
		closeCtx, cancel := boundedContext(ctx, releaseStepTimeout)
		err = manager.closeCapturedNative(closeCtx, openCodeControl.controller, openCodeControl.owner, openCodeControl.exit)
		cancel()
		if err != nil {
			manager.mu.Lock()
			manager.openCodeControls[binding.ID] = openCodeControl
			manager.mu.Unlock()
			return err
		}
		manager.mu.Lock()
		delete(manager.pauseDrained, binding.ID)
		manager.mu.Unlock()
		return nil
	default:
		if candidateControl == nil || candidateControl.descriptor.AdapterID != binding.AdapterID {
			return errors.New("candidate controller absent")
		}
		closeCtx, cancel := boundedContext(ctx, releaseStepTimeout)
		err := candidateControl.bridge.Close(closeCtx)
		cancel()
		if err != nil || !candidateControl.controller.Idle() {
			return errors.New("candidate bridge drain or idle state unconfirmed")
		}
		manager.mu.Lock()
		if manager.candidateControls[binding.ID] != candidateControl {
			manager.mu.Unlock()
			return errors.New("candidate control generation changed")
		}
		delete(manager.candidateControls, binding.ID)
		manager.mu.Unlock()
		closeCtx, cancel = boundedContext(ctx, releaseStepTimeout)
		err = manager.closeCapturedNative(closeCtx, candidateControl.controller, candidateControl.owner, candidateControl.exit)
		cancel()
		if err != nil {
			manager.mu.Lock()
			manager.candidateControls[binding.ID] = candidateControl
			manager.mu.Unlock()
		}
		return err
	}
}

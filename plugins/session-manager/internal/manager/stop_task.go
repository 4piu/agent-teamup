package manager

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// codexTaskStopper is intentionally adapter-local. Other managed harnesses
// have not established both an exact native target and terminal proof.
type codexTaskStopper interface {
	Interrupt(context.Context, string, string) (codex.InterruptReceipt, error)
}

func (manager *NativeManager) stopTask(ctx context.Context, request MutationRequest) service.Outcome {
	unlock, lockErr := manager.lockPauseAction(ctx, request.Input.BindingID)
	if lockErr != nil {
		return failure("provider_unavailable", "Stop task was cancelled before worker control was acquired")
	}
	defer unlock()

	binding, err := manager.store.Get(ctx, request.Input.BindingID)
	if err != nil {
		return storeFailure(err)
	}
	if binding.AdapterID != codex.AdapterID {
		return failure("unsupported_operation", "this managed harness has no proven standalone Stop task control")
	}
	if manager.fences == nil {
		return failure("plugin_unavailable", "the managed delivery fence is unavailable")
	}
	binding, journal, replay, err := manager.store.ReserveStopTask(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision,
	})
	if err != nil {
		if errors.Is(err, store.ErrUnresolvedStop) {
			return failure("state_unknown", "a previous Stop task has an unknown native outcome; wait for the task to settle before another Stop")
		}
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	manager.mu.Lock()
	control := manager.controls[binding.ID]
	manager.mu.Unlock()
	if control == nil || control.threadID != binding.NativeLocator || channelClosed(control.controller.Done()) {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "state_unknown", "the exact managed Codex controller is unavailable")
	}
	stopper, ok := control.controller.(codexTaskStopper)
	if !ok {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "unsupported_operation", "the Codex controller has no proven Stop task control")
	}

	fence, err := manager.fences.DeliveryFence(ctx, binding.MemberID)
	if err != nil || fence.State != "fenced" || fence.OperationToken != binding.PauseToken || fence.Revision != binding.PauseFenceRevision {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "state_unknown", "the exact managed delivery fence could not be confirmed")
	}
	readCtx, cancelRead := boundedContext(ctx, releaseStepTimeout)
	thread, err := control.controller.Read(readCtx, binding.NativeLocator, true)
	cancelRead()
	if err != nil || thread.ID != binding.NativeLocator || channelClosed(control.controller.Done()) {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "state_unknown", "the exact active Codex turn could not be observed")
	}
	if thread.Status.Type != "active" {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "turn_active", "the native conversation has no active task to stop")
	}
	turnID := ""
	for _, turn := range thread.Turns {
		if turn.Status == "inProgress" {
			if turnID != "" || turn.ID == "" || len(turn.ID) > 256 {
				return manager.finishStopTask(ctx, request.CommandID, "failed", "state_unknown", "Codex did not expose exactly one active turn")
			}
			turnID = turn.ID
		}
	}
	if turnID == "" {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "state_unknown", "Codex did not expose exactly one active turn")
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	err = manager.store.PinStopTask(persistCtx, request.CommandID, turnID)
	cancelPersist()
	if err != nil {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "internal_error", "the native Stop task target could not be recorded")
	}
	manager.mu.Lock()
	stillOwned := manager.controls[binding.ID] == control
	manager.mu.Unlock()
	if !stillOwned || channelClosed(control.controller.Done()) {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "state_unknown", "the exact Codex controller exited before Stop task")
	}
	persistCtx, cancelPersist = persistenceContext(ctx)
	err = manager.store.MarkStopTaskSubmitted(persistCtx, request.CommandID)
	cancelPersist()
	if err != nil {
		return manager.finishStopTask(ctx, request.CommandID, "failed", "internal_error", "the native Stop task submission boundary could not be recorded")
	}
	interruptCtx, cancelInterrupt := boundedContext(ctx, controllerStartupTimeout)
	manager.recordControl(ctx, binding.ID, turnlog.ControlStopTask, "requested")
	receipt, interruptErr := stopper.Interrupt(interruptCtx, binding.NativeLocator, turnID)
	cancelInterrupt()
	if interruptErr != nil {
		if native, ok := codex.AsControllerError(interruptErr); ok && native.DefiniteNoEffect && !native.OutcomeUnknown {
			return manager.finishStopTask(ctx, request.CommandID, "failed", "turn_active", "the exact turn was no longer active when Codex rejected Stop task")
		}
		return manager.finishStopTask(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact Codex interruption has no confirmed terminal result")
	}
	if receipt.ThreadID != binding.NativeLocator || receipt.TurnID != turnID || receipt.Status != "interrupted" {
		return manager.finishStopTask(ctx, request.CommandID, "outcome_unknown", "state_unknown", "Codex returned no matching interrupted terminal receipt")
	}
	return manager.finishStopTask(ctx, request.CommandID, "succeeded", "", "")
}

func (manager *NativeManager) finishStopTask(ctx context.Context, commandID, terminal, code, summary string) service.Outcome {
	persistCtx, cancel := persistenceContext(ctx)
	binding, err := manager.store.CompleteStopTask(persistCtx, commandID, terminal, code, summary)
	cancel()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	if terminal == "succeeded" {
		return service.Outcome{Terminal: terminal, Result: binding.Projection()}
	}
	return service.Outcome{Terminal: terminal, Code: code, Summary: summary}
}

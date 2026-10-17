package manager

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// CancelRecorder is the core's passive record-cancel finalizer: it applies a
// cancel's durable decision to the target spawn (cancelling only when
// admitted). Without it the decision stays local, and the spawn's ordinary
// report path is unchanged.
type CancelRecorder interface {
	RecordCancel(ctx context.Context, record teamup.CancelRecord) error
}

// Cancel admits an operator's worker.cancel. The control ID derives from the
// cancel command, so a replay finds its own obligation. The hold opens before
// admission; a definite refusal releases it. After admission the cut-off
// commands' contexts are cancelled at once; the removal path proves cleanup.
func (manager *NativeManager) Cancel(ctx context.Context, request CancelRequest) service.Outcome {
	controlID, err := operatorControlID(request.CommandID)
	if err != nil {
		return failure("invalid_command", "the command identity is invalid")
	}
	admission := store.ControlRequest{ControlID: controlID, Source: "cancel",
		BindingID: request.Input.BindingID, TargetCommandID: request.Input.CommandID, OperationVersion: 1, Options: json.RawMessage(`{}`)}
	// A replay answers from the stored control, whatever its cleanup state,
	// and never reopens its hold; a different request under the same ID
	// conflicts.
	if _, found, err := manager.store.BindingControl(ctx, controlID); err != nil {
		return storeFailure(err)
	} else if found {
		control, decision, _, err := manager.store.AdmitControl(ctx, admission)
		if err != nil {
			return storeFailure(err)
		}
		return manager.cancelOutcome(control, decision)
	}
	holdID := store.ControlHoldID(controlID)
	if err := manager.openHold(ctx, holdID); err != nil {
		return failure("state_unknown", "the cancel's hold could not be opened")
	}
	control, decision, _, err := manager.store.AdmitControl(ctx, admission)
	if err != nil {
		if client := manager.holdClient(); client != nil {
			_, _ = client.ReleaseWorkHold(ctx, holdID)
		}
		for _, refusal := range []error{store.ErrCommandConflict, store.ErrNotFound, store.ErrCutOff} {
			if errors.Is(err, refusal) {
				return storeFailure(refusal)
			}
		}
		return failure("state_unknown", "the cancel could not be admitted")
	}
	if decision == "admitted" {
		manager.cancelCaptured(ctx, control)
	}
	// The decision is durable here first; the core applies it. A failure is
	// retried by every removal pass, and the hold stays until it succeeds.
	_ = manager.reportCancelDecision(ctx, control)
	return manager.cancelOutcome(control, decision)
}

// cancelOutcome is the cancel's admission decision. With the core's
// record-cancel finalizer configured, the core completes the cancel command
// itself when it records the decision (retried until acknowledged), so the
// command is not also reported as an ordinary result.
func (manager *NativeManager) cancelOutcome(control store.BindingControl, decision string) service.Outcome {
	_, completedByCore := manager.controlCore.(CancelRecorder)
	return service.Outcome{Terminal: "succeeded", CoreCompletes: completedByCore,
		Result: map[string]any{"control_id": control.ControlID, "decision": decision, "revision": control.Revision}}
}

// cancelCaptured cancels the contexts of the commands a control captured.
func (manager *NativeManager) cancelCaptured(ctx context.Context, control store.BindingControl) {
	links, err := manager.store.ObligationLinks(ctx, control.ControlID, control.Revision)
	if err != nil {
		return
	}
	var captured []string
	for _, link := range links {
		if link.Kind == store.ResourceCapturedCreator && link.Disposition == "pending" {
			captured = append(captured, link.Identity)
		}
	}
	manager.commandContexts.cancel(captured...)
}

// CloseUnresolved closes one exact cleanup item as unresolved by the
// operator (D9). The resource keeps its fence; the removal path then
// finishes the obligation partial and releases its hold.
func (manager *NativeManager) CloseUnresolved(ctx context.Context, request CloseUnresolvedRequest) service.Outcome {
	input := request.Input
	err := manager.store.CloseUnresolved(ctx, input.ControlID, input.Revision, input.ResourceID, input.Confirm)
	switch {
	case err == nil:
	case errors.Is(err, store.ErrRevision):
		return failure("revision_conflict", "the cleanup obligation has a newer revision")
	case errors.Is(err, store.ErrNotFound):
		return failure("not_found", "the cleanup item does not exist")
	case errors.Is(err, store.ErrPhase):
		return failure("not_closable", "the cleanup item is already settled, or its obligation is final")
	default:
		return failure("state_unknown", "the cleanup item could not be closed")
	}
	return service.Outcome{Terminal: "succeeded", Result: map[string]any{"control_id": input.ControlID, "revision": input.Revision,
		"resource_id": input.ResourceID, "disposition": "unresolved_by_operator"}}
}

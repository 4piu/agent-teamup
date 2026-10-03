package manager

import (
	"context"
	"fmt"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (acquisition *nativeAcquisition) recordProcess(ctx context.Context, bindingID string, controller any) error {
	acquisition.bindingID = bindingID
	process, ok := controller.(interface{ ProcessID() int })
	if !ok { // In-process test controllers have no kernel process to observe.
		return nil
	}
	identity, err := acquisition.manager.processObserver.Capture(process.ProcessID())
	if err != nil {
		return fmt.Errorf("capture native controller process: %w", err)
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	return acquisition.manager.store.RecordNativeProcess(persistCtx, bindingID, acquisition.commandID, identity)
}

// reconcileNativeProcesses observes prior acquisitions; it never stops a
// process, replays native input or infers the result of an interrupted turn.
func (manager *NativeManager) reconcileNativeProcesses(ctx context.Context) {
	var after string
	for {
		bindings, next, err := manager.store.List(ctx, after, 100)
		if err != nil {
			return
		}
		for _, binding := range bindings {
			if ctx.Err() != nil {
				return
			}
			record, found, err := manager.store.NativeProcess(ctx, binding.ID)
			if err != nil || !found {
				continue
			}
			if !record.Exited {
				absent, observeErr := manager.processObserver.Absent(record.Identity)
				if observeErr != nil || !absent {
					summary := "waiting for the previous native controller and its owned process group to terminate"
					if observeErr != nil {
						summary = "cannot verify previous native controller termination: " + observeErr.Error()
					}
					_ = manager.store.RecordNativeProcessProblem(ctx, binding.ID, record.AcquisitionID, summary)
					continue
				}
				if err = manager.store.MarkNativeProcessExited(ctx, binding.ID, record.AcquisitionID); err != nil {
					continue
				}
			}
			// Exact acquisition matching prevents stale exit evidence from
			// releasing a later controller's claim.
			if binding.ControlOwner != nil && binding.ControlOwner.ControlMode == "managed" && binding.ControlOwner.AcquisitionID == record.AcquisitionID {
				captured := store.ControlRelease{MemberID: binding.MemberID, Owner: *binding.ControlOwner}
				if manager.store.PrepareControlRelease(ctx, captured) == nil {
					manager.reconcileControlRelease(ctx, captured)
				}
			}
			if binding.PendingControlClaim != nil && binding.PendingControlClaim.AcquisitionID == record.AcquisitionID {
				_ = manager.store.MarkControlClaimNativeExited(ctx, binding.ID, record.AcquisitionID)
				manager.reconcileControlCleanup(ctx)
			}
			current, readErr := manager.store.Get(ctx, binding.ID)
			if readErr == nil && current.ActiveCommandID == "" && current.PauseState == "none" &&
				current.ControllerState == "unknown" && current.TurnState == "unknown" && current.AttachmentState == "unknown" &&
				current.PendingControlClaim == nil && current.PendingOwnerRelease == nil && (current.ControlOwner == nil || current.ControlOwner.ControlMode == "byoc") {
				_, _ = manager.store.ReconcileRecordedControllerAbsent(ctx, current.ID, current.Revision, record.AcquisitionID)
			}
		}
		if next == "" {
			return
		}
		after = next
	}
}

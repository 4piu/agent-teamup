package manager

import (
	"context"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (acquisition *nativeAcquisition) recordProcess(ctx context.Context, bindingID string, controller any) error {
	acquisition.bindingID = bindingID
	if err := acquisition.captureProcess(controller); err != nil {
		return err
	}
	acquisition.exit.mu.Lock()
	identity, captured := acquisition.exit.processIdentity, acquisition.exit.processCaptureAttempted
	acquisition.exit.mu.Unlock()
	if !captured {
		return nil
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	// The process row is the acquisition's first durable reference, so the
	// acquisition hold is opened first, under the sweep lock.
	journal, found, err := acquisition.manager.store.Journal(persistCtx, acquisition.commandID)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("the acquisition journal is missing")
	}
	transferred := false
	err = acquisition.manager.transferToAcquisition(persistCtx, store.AcquisitionID(journal), func() error {
		if acquisition.launchAttempt != nil && acquisition.launchAttempt.Purpose == "worker" {
			err := acquisition.manager.store.TransferWorkerLaunch(persistCtx, acquisition.launchAttempt.ID, acquisition.launchOwner, bindingID, acquisition.commandID, identity)
			if err == nil {
				acquisition.launchAttempt.State = "transferred"
				transferred = true
			}
			return err
		}
		return acquisition.manager.store.RecordNativeProcess(persistCtx, bindingID, acquisition.commandID, identity)
	})
	if transferred {
		acquisition.manager.sweepQuietly() // the launch hold is now released
	}
	return err
}

// captureProcess retains exact process identity before protocol setup, including
// launches that fail before a durable binding exists. A failed capture cannot
// later be replaced by evidence from a reused PID.
func (acquisition *nativeAcquisition) captureProcess(controller any) error {
	process, ok := controller.(interface{ ProcessID() int })
	if !ok { // In-process test controllers have no kernel process to observe.
		return nil
	}
	acquisition.exit.mu.Lock()
	defer acquisition.exit.mu.Unlock()
	if acquisition.exit.processCaptureAttempted {
		return acquisition.exit.processCaptureError
	}
	identity, err := acquisition.manager.processObserver.Capture(process.ProcessID())
	acquisition.exit.processCaptureAttempted = true
	acquisition.exit.processIdentity = identity
	if err != nil {
		acquisition.exit.processCaptureError = fmt.Errorf("capture native controller process: %w", err)
	}
	if err == nil && acquisition.reservation != nil {
		ctx, cancel := persistenceContext(context.Background())
		err = acquisition.manager.store.RecordReservationProcess(ctx, acquisition.commandID, acquisition.reservation.attempt, identity)
		cancel()
		if err != nil {
			acquisition.exit.processCaptureError = err
		}
	}
	if err == nil && acquisition.launchAttempt != nil {
		ctx, cancel := persistenceContext(context.Background())
		err = acquisition.manager.store.RecordWorkerLaunchProcess(ctx, acquisition.launchAttempt.ID, acquisition.launchOwner, identity)
		cancel()
		if err != nil {
			acquisition.exit.processCaptureError = err
		} else {
			acquisition.launchAttempt.ProcessEvidence = &identity
		}
	}
	return acquisition.exit.processCaptureError
}

// reconcileNativeProcesses observes prior acquisitions; it never stops a
// process, replays native input or infers the result of an interrupted turn.
func (manager *NativeManager) reconcileNativeProcesses(ctx context.Context) {
	defer manager.sweepQuietly()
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

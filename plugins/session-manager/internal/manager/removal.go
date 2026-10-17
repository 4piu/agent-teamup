package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// The removal loop uses the core's service-control types directly.
type (
	ServiceControl       = teamup.ServiceControl
	BindingRetirement    = teamup.BindingRetirement
	RemovalNativeSession = teamup.RemovalNativeSession
	RemovalCreators      = teamup.RemovalCreators
	RemovalResult        = teamup.RemovalResult
)

// ControlCoreClient is the core's service-control surface.
type ControlCoreClient interface {
	ListServiceControls(ctx context.Context, after string) ([]ServiceControl, string, error)
	ConsumeServiceControl(ctx context.Context, controlID string, handover teamup.ObligationHandover) error
	RetireServiceBinding(ctx context.Context, bindingID string) (BindingRetirement, error)
	ReportControlCleanup(ctx context.Context, controlID string, report teamup.CleanupReport) (string, error)
}

const (
	holdPrefixControl = "ctl:"
	// removalTerminateGrace is the SIGTERM wait before SIGKILL for a process
	// group that has no live controller handle.
	removalTerminateGrace = 10 * time.Second
	maxControlPages       = 1000
	// removalInterval paces the control path; each pass lists the core's
	// unconsumed controls and retries every unprovable removal.
	removalInterval = 2 * time.Second
)

// RunRemovalReconciler runs the control path on its own loop, independent of
// ordinary work and automatic recovery, until ctx ends. An unprovable
// removal keeps its obligation and hold and is retried on the next pass.
func (manager *NativeManager) RunRemovalReconciler(ctx context.Context) {
	ticker := time.NewTicker(removalInterval)
	defer ticker.Stop()
	for {
		_ = manager.RunRemovalPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func controlHoldID(controlID string) string { return store.ControlHoldID(controlID) }

// SetControlCoreClient enables the dismissal control path.
func (manager *NativeManager) SetControlCoreClient(client ControlCoreClient) {
	manager.controlCore = client
}

// errRemovalPending means the removal cannot be proved yet; its obligation
// and hold stay, and a later pass retries. RunRemovalPass records the reason
// on the control, where worker.inspect shows it.
var errRemovalPending = errors.New("removal is not yet provable")

func pending(reason string) error { return fmt.Errorf("%w: %s", errRemovalPending, reason) }

// RunRemovalPass admits new dismissal controls from the core and advances
// every open local removal. It is the control path: it takes no ordinary
// worker slot, and it is safe to run concurrently with ordinary work.
func (manager *NativeManager) RunRemovalPass(ctx context.Context) error {
	var joined error
	if manager.controlCore != nil {
		joined = errors.Join(joined, manager.admitCoreControls(ctx))
	}
	controls, err := manager.store.OpenBindingControls(ctx)
	if err != nil {
		return errors.Join(joined, err)
	}
	for _, control := range controls {
		if ctx.Err() != nil {
			return errors.Join(joined, ctx.Err())
		}
		err := manager.advanceRemoval(ctx, control)
		if err != nil && ctx.Err() == nil {
			// No hold stays without a recorded reason, whatever the failure.
			if recordErr := manager.store.RecordRemovalPending(ctx, control.ControlID, err.Error()); recordErr != nil {
				joined = errors.Join(joined, recordErr)
			}
		}
		if err != nil && !errors.Is(err, errRemovalPending) {
			joined = errors.Join(joined, fmt.Errorf("removal %s: %w", control.ControlID, err))
		}
	}
	if ctx.Err() == nil {
		joined = errors.Join(joined, manager.runLateStops(ctx))
	}
	return joined
}

// admitCoreControls traverses every unconsumed control once. Each is handed
// over in order: the successor hold, then the local obligation (the first,
// manager-side boundary), then the core consume. Every step replays.
func (manager *NativeManager) admitCoreControls(ctx context.Context) error {
	after := ""
	for page := 0; page < maxControlPages; page++ {
		controls, next, err := manager.controlCore.ListServiceControls(ctx, after)
		if err != nil {
			return fmt.Errorf("list service controls: %w", err)
		}
		for _, control := range controls {
			// A control admitted earlier (its consume answer was lost) is
			// consumed again with its stored tuple, without reopening a hold
			// its finished cleanup may already have released.
			local, found, err := manager.store.BindingControl(ctx, control.ControlID)
			if err != nil {
				return err
			}
			if !found {
				if control.Kind == "abandon" {
					err = manager.admitAbandon(ctx, control)
				} else {
					err = manager.admitRemoval(ctx, control.ControlID, control.BindingID, "dismissal", control.Options, nil)
				}
				if err != nil {
					return err
				}
				// The handover names the exact local obligation and open
				// successor hold, read back from the store.
				if local, found, err = manager.store.BindingControl(ctx, control.ControlID); err != nil {
					return err
				}
				if !found {
					return fmt.Errorf("service control %s has no local obligation", control.ControlID)
				}
			}
			handover := teamup.ObligationHandover{ID: local.ControlID, Revision: local.Revision, HoldID: local.HoldID}
			if err := manager.controlCore.ConsumeServiceControl(ctx, control.ControlID, handover); err != nil {
				return fmt.Errorf("consume service control %s: %w", control.ControlID, err)
			}
		}
		if next == "" {
			return nil
		}
		after = next
	}
	return errors.New("service control listing did not finish")
}

// admitRemoval opens the control's hold before its local obligation, so the
// server never loses the work between the two stores. A definite refusal
// records no obligation, so its hold is released rather than kept unknown.
func (manager *NativeManager) admitRemoval(ctx context.Context, controlID, bindingID, source string, options json.RawMessage, expectedRevision *int64) error {
	if err := manager.openHold(ctx, controlHoldID(controlID)); err != nil {
		return err
	}
	if _, _, err := manager.store.AdmitRemoval(ctx, controlID, bindingID, source, options, expectedRevision); err != nil {
		if errors.Is(err, store.ErrRevision) || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrCommandConflict) {
			if client := manager.holdClient(); client != nil {
				if _, releaseErr := client.ReleaseWorkHold(ctx, controlHoldID(controlID)); releaseErr != nil {
					err = errors.Join(err, fmt.Errorf("release refused removal hold: %w", releaseErr))
				}
			}
		}
		return fmt.Errorf("admit removal %s: %w", controlID, err)
	}
	return nil
}

// admitAbandon hands an abandon control over like a dismissal: the successor
// hold first, then the operation-scope obligation. Its target is the exact
// command; a null binding is never filled in from the wire, and the store
// resolves the command's own records only. The core's captured and after
// effect epochs are kept with the request.
func (manager *NativeManager) admitAbandon(ctx context.Context, control ServiceControl) error {
	if err := manager.openHold(ctx, controlHoldID(control.ControlID)); err != nil {
		return err
	}
	options, err := json.Marshal(map[string]any{"options": control.Options,
		"effect_epoch_captured": control.EffectEpochCaptured, "effect_epoch_after": control.EffectEpochAfter})
	if err != nil {
		return err
	}
	if _, _, _, err := manager.store.AdmitControl(ctx, store.ControlRequest{ControlID: control.ControlID, Source: "abandon",
		TargetCommandID: control.TargetCommandID, OperationVersion: 1, Options: options}); err != nil {
		if errors.Is(err, store.ErrCommandConflict) {
			if client := manager.holdClient(); client != nil {
				if _, releaseErr := client.ReleaseWorkHold(ctx, controlHoldID(control.ControlID)); releaseErr != nil {
					err = errors.Join(err, fmt.Errorf("release refused abandon hold: %w", releaseErr))
				}
			}
		}
		return fmt.Errorf("admit abandon %s: %w", control.ControlID, err)
	}
	// Cancel the abandoned command's running flights at once.
	if local, found, err := manager.store.BindingControl(ctx, control.ControlID); err == nil && found {
		manager.cancelCaptured(ctx, local)
	}
	return nil
}

// advanceRemoval moves one obligation as far as current evidence allows. A
// binding-scope control (dismissal, remove, cancel) retires and removes its
// binding; an operation-scope abandon resolves only its command's creators
// and finalizes without touching the binding.
func (manager *NativeManager) advanceRemoval(ctx context.Context, control store.BindingControl) error {
	decisionErr := manager.reportCancelDecision(ctx, control)
	if control.State == "pending" && control.Scope == "operation" {
		result, err := manager.proveAbandon(ctx, control)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if _, err := manager.store.FinalizeObligation(ctx, control.ControlID, control.Revision, encoded); errors.Is(err, store.ErrCleanupPending) {
			return pending("an abandoned operation's creator is not yet resolved")
		} else if err != nil {
			return err
		}
		finalized, _, err := manager.store.BindingControl(ctx, control.ControlID)
		if err != nil {
			return err
		}
		control = finalized
	}
	if control.State == "pending" {
		if !control.CoreRetired {
			if err := manager.retireRemovedBinding(ctx, control); err != nil {
				return err
			}
		}
		result, err := manager.proveRemoval(ctx, control)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if control, err = manager.store.FinishRemoval(ctx, control.ControlID, encoded); err != nil {
			return err
		}
	}
	if control.State == "final" {
		// The core learns a cancel's obligation from its record-cancel; the
		// cleanup report follows that, never precedes it.
		if control.Source == "cancel" && decisionErr != nil {
			return decisionErr
		}
		// An operator's worker.remove is a manager-local obligation: the core has
		// no control for it, so it is not reported there.
		if control.Source != "operator" {
			if err := manager.reportControlCleanup(ctx, control); err != nil {
				return err
			}
		}
		if control.Source == "cancel" && control.Decision == "admitted" && control.Outcome == "cleaned" {
			// Only a proved cancellation makes the spawn cancelled; a partial
			// cleanup leaves its request outcome unproved.
			if err := manager.reportCancellationProof(ctx, control); err != nil {
				return err
			}
		}
		if err := manager.store.MarkControlReported(ctx, control.ControlID); err != nil {
			return err
		}
		control.State = "reported"
	}
	if control.State == "reported" {
		if decisionErr != nil {
			// The core has not yet acknowledged the cancel's decision.
			return decisionErr
		}
		// The exact hold release is a durable step of its own: hold DELETE
		// stays allowed during server drain while listing does not, and the
		// core answers a repeated DELETE with the released hold. A failure
		// keeps the control reported and is retried on the next pass.
		if client := manager.holdClient(); client != nil {
			if _, err := client.ReleaseWorkHold(ctx, control.HoldID); err != nil {
				return fmt.Errorf("release removal hold: %w", err)
			}
		}
		if err := manager.store.MarkControlReleased(ctx, control.ControlID); err != nil {
			return err
		}
	}
	manager.sweepQuietly()
	return nil
}

// retireRemovedBinding commits the second, core-side boundary and then
// reconciles a control claim that may have committed in the gap between the
// two stores. The core's current owner snapshot answers it: a claim replay
// would be refused once the binding is retired.
func (manager *NativeManager) retireRemovedBinding(ctx context.Context, control store.BindingControl) error {
	if manager.controlCore == nil {
		return pending("no core client to retire the binding")
	}
	retirement, err := manager.controlCore.RetireServiceBinding(ctx, control.BindingID)
	if err != nil {
		return fmt.Errorf("retire binding: %w", err)
	}
	binding, err := manager.store.Get(ctx, control.BindingID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil && binding.PendingControlClaim != nil {
		claim := binding.PendingControlClaim
		owner := retirement.ControlOwner
		committed := owner != nil && owner.ControlMode == "managed" && owner.BindingID == claim.BindingID && owner.AcquisitionID == claim.AcquisitionID
		member := binding.MemberID
		if member == "" {
			member = retirement.MemberID
		}
		if committed && member != "" {
			// The claim committed before retirement: record the exact owner,
			// so cleanup accounts for it (and an operator remove hands it back).
			if _, err := manager.store.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, member, storeOwner(*owner)); err != nil {
				return err
			}
		} else if err := manager.store.ForgetControlClaim(ctx, binding.ID, claim.AcquisitionID); err != nil {
			return err
		}
	}
	return manager.store.MarkControlCoreRetired(ctx, control.ControlID)
}

// proveRemoval stops what the binding owns and resolves its creators. It
// returns errRemovalPending while any resource or creator is unresolved.
func (manager *NativeManager) proveRemoval(ctx context.Context, control store.BindingControl) (RemovalResult, error) {
	binding, err := manager.store.Get(ctx, control.BindingID)
	known := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return RemovalResult{}, err
	}
	// Preemption (P3b D2): the cutoff is already committed, so the captured
	// commands are cancelled and their controller and process stopped now,
	// without waiting for them to finish on their own.
	manager.cancelCaptured(ctx, control)
	closed, err := manager.closedCreators(ctx, control)
	if err != nil {
		return RemovalResult{}, err
	}
	if known {
		if err := manager.closeBindingControls(ctx, binding.ID); err != nil {
			return RemovalResult{}, pending("stopping the controller: " + err.Error())
		}
		record, recorded, err := manager.store.NativeProcess(ctx, binding.ID)
		if err != nil {
			return RemovalResult{}, err
		}
		if recorded && !record.Exited {
			if stopped, err := manager.linkAndStopProcess(ctx, control, record.Identity, closed); err != nil {
				return RemovalResult{}, err
			} else if stopped {
				if err := manager.store.MarkNativeProcessExited(ctx, binding.ID, record.AcquisitionID); err != nil {
					return RemovalResult{}, err
				}
			}
		}
	}
	// A cut-off command must return (its journal terminal) before its
	// creators are known; until then the obligation waits, with a reason. An
	// operator can close that wait as unresolved (D9).
	if known && binding.ActiveCommandID != "" && !closed[store.ResourceCapturedCreator+":"+binding.ActiveCommandID] {
		return RemovalResult{}, pending("a cut-off operation has not returned yet; its native call was cancelled")
	}
	attempts, reservations, err := manager.store.BindingCreators(ctx, control.BindingID)
	if err != nil {
		return RemovalResult{}, err
	}
	processCreated := false
	for _, attempt := range attempts {
		if closed[store.ResourceLaunchAttempt+":"+attempt.ID] {
			continue // closed as unresolved by the operator; stays fenced
		}
		switch attempt.State {
		case "attempted":
			return RemovalResult{}, pending("a launch attempt is still owned by an operation")
		case "unresolved":
			if attempt.ProcessEvidence == nil {
				return RemovalResult{}, pending("launch attempt " + attempt.ID + " has no recorded process identity")
			}
			// A process the operator closed (D9) keeps its creator unsettled.
			if stopped, err := manager.linkAndStopProcess(ctx, control, *attempt.ProcessEvidence, closed); err != nil {
				return RemovalResult{}, err
			} else if stopped {
				if err := manager.store.SettleUnresolvedLaunch(ctx, attempt.ID, *attempt.ProcessEvidence); err != nil {
					return RemovalResult{}, err
				}
			}
		}
		processCreated = processCreated || attempt.ProcessEvidence != nil
	}
	for _, reservation := range reservations {
		if closed[store.ResourceReservation+":"+reservation.CommandID] {
			continue // closed as unresolved by the operator; stays fenced
		}
		switch reservation.State {
		case "reserved", "registered", "launch_attempted":
			return RemovalResult{}, pending("creating reservation " + reservation.CommandID + " is still in progress")
		case "launch_unresolved":
			if reservation.ProcessEvidence == nil {
				return RemovalResult{}, pending("creating reservation " + reservation.CommandID + " has no recorded process identity")
			}
			// A process the operator closed (D9) keeps its creator unsettled.
			if stopped, err := manager.linkAndStopProcess(ctx, control, *reservation.ProcessEvidence, closed); err != nil {
				return RemovalResult{}, err
			} else if stopped {
				if err := manager.store.SettleUnresolvedReservation(ctx, reservation.CommandID, *reservation.ProcessEvidence); err != nil {
					return RemovalResult{}, err
				}
			}
		}
		processCreated = processCreated || reservation.ProcessEvidence != nil
	}
	// Late handles and captured inspections linked to this obligation are
	// stopped the same way.
	if err := manager.stopLinkedProcesses(ctx, control); err != nil {
		return RemovalResult{}, err
	}
	if err := manager.stopInspections(ctx, control, closed); err != nil {
		return RemovalResult{}, err
	}
	// The conversation's archive or delete runs only now, over its own
	// cleanup connection, after the worker's processes are proved stopped.
	if known {
		if err := manager.runDispositions(ctx, control, binding); err != nil {
			return RemovalResult{}, err
		}
	}
	// An operator removal hands the exact owner back only now, after the
	// controller, its recorded process group and every creator are proved
	// gone. A dismissal keeps the retired owner row as history.
	if known && control.Source == "operator" && !closedWorkerPrerequisite(closed) {
		// A D9-closed worker prerequisite is not proof the old worker
		// stopped: the exact owner is not handed back.
		if err := manager.handBackRetiredOwner(ctx, binding.ID); err != nil {
			return RemovalResult{}, pending("handing back control: " + err.Error())
		}
	}
	result := RemovalResult{ControllerProcess: "proved", Deletion: "not_requested",
		Creators: RemovalCreators{State: "resolved", Count: len(attempts) + len(reservations)}}
	requested, action, disposition, err := manager.store.ConversationDisposition(ctx, control.ControlID, control.Revision)
	if err != nil {
		return RemovalResult{}, err
	}
	conversation := "retained"
	if requested != store.ConversationKeep {
		// The disposition's outcome (provisional result JSON, B4 §2):
		// performed only with the route's proof, otherwise named.
		switch {
		case disposition == "satisfied" && (action == store.ActionArchive || action == store.ActionDelete):
			result.Deletion, conversation = "performed", map[string]string{store.ActionArchive: "archived", store.ActionDelete: "deleted"}[action]
		case disposition == "not_performed":
			result.Deletion, conversation = "not_performed", "not_performed"
		case disposition == "unresolved_by_operator" && action != store.ActionRetain:
			result.Deletion, conversation = "unresolved_by_operator", "unresolved_by_operator"
		default:
			// Refused (unsupported, unverified, scope or ownership unknown):
			// the conversation is kept and the request ends partial.
			result.Deletion = "unsupported"
		}
	}
	switch {
	case known && binding.NativeLocator != "":
		namespace, locator := binding.SubjectNamespace, binding.NativeLocator
		result.NativeSession = RemovalNativeSession{State: conversation, SubjectNamespace: &namespace, SubjectValue: &locator}
	case len(closed) != 0:
		result.NativeSession = RemovalNativeSession{State: "unknown"}
	case !processCreated:
		// No creator ever started a process, so no native conversation can
		// exist for this binding.
		result.NativeSession = RemovalNativeSession{State: "no_effect"}
	default:
		return RemovalResult{}, pending("a native process ran but no conversation identity was recorded")
	}
	markOperatorClosed(&result, closed)
	return result, nil
}

// markOperatorClosed keeps a D9 close visible in the result: closing a wait
// proves nothing, so a closed item leaves the controller process and the
// creators unresolved (and, above, the conversation unknown unless its
// identity is recorded), never proved, resolved or no_effect. A core that
// cannot take these values refuses the report, which then stays pending
// with its hold until the P3b result contract accepts them.
func markOperatorClosed(result *RemovalResult, closed map[string]bool) {
	if len(closed) == 0 {
		return
	}
	result.ControllerProcess = "unresolved_by_operator"
	result.Creators.State = "unresolved_by_operator"
}

// terminateRecorded stops a recorded owned process group with no controller
// handle and proves it absent. A mismatched identity is never signalled.
func (manager *NativeManager) terminateRecorded(identity nativeprocess.Identity) error {
	absent, err := manager.processObserver.Terminate(identity, removalTerminateGrace)
	if errors.Is(err, nativeprocess.ErrIdentityMismatch) {
		return fmt.Errorf("%w: the recorded process identity no longer matches: %w", errRemovalPending, err)
	}
	if err != nil {
		return pending("terminating the recorded process group: " + err.Error())
	}
	if !absent {
		return pending("the recorded process group survived termination")
	}
	return nil
}

// closeBindingControls stops the binding's live controller, whatever its
// harness, without draining: a removed member's turn is not finished. It
// never releases the owner; proveRemoval hands it back after full proof.
func (manager *NativeManager) closeBindingControls(ctx context.Context, bindingID string) error {
	manager.mu.Lock()
	codexControl := manager.controls[bindingID]
	delete(manager.controls, bindingID)
	claudeControl := manager.claudeControls[bindingID]
	delete(manager.claudeControls, bindingID)
	copilotControl := manager.copilotControls[bindingID]
	delete(manager.copilotControls, bindingID)
	cursorControl := manager.cursorControls[bindingID]
	delete(manager.cursorControls, bindingID)
	candidateControl := manager.candidateControls[bindingID]
	delete(manager.candidateControls, bindingID)
	openCodeControl := manager.openCodeControls[bindingID]
	delete(manager.openCodeControls, bindingID)
	manager.mu.Unlock()
	var joined error
	if codexControl != nil {
		joined = errors.Join(joined, manager.closeCapturedNative(ctx, codexControl.controller, nil, codexControl.exit), codexControl.plane.Close())
	}
	if claudeControl != nil {
		joined = errors.Join(joined, manager.closeCapturedNative(ctx, claudeControl.controller, nil, claudeControl.exit), claudeControl.plane.Close())
	}
	if copilotControl != nil {
		if copilotControl.bridge != nil {
			joined = errors.Join(joined, copilotControl.bridge.Close(ctx))
		}
		if copilotControl.controller != nil {
			joined = errors.Join(joined, manager.closeCapturedNative(ctx, copilotControl.controller, nil, copilotControl.exit))
		}
	}
	if cursorControl != nil {
		if cursorControl.bridge != nil {
			joined = errors.Join(joined, cursorControl.bridge.Close(ctx))
		}
		if cursorControl.controller != nil {
			joined = errors.Join(joined, manager.closeCapturedNative(ctx, cursorControl.controller, nil, cursorControl.exit))
		}
	}
	if candidateControl != nil {
		if candidateControl.bridge != nil {
			joined = errors.Join(joined, candidateControl.bridge.Close(ctx))
		}
		if candidateControl.controller != nil {
			joined = errors.Join(joined, manager.closeCapturedNative(ctx, candidateControl.controller, nil, candidateControl.exit))
		}
	}
	if openCodeControl != nil {
		joined = errors.Join(joined, manager.closeCapturedNative(ctx, openCodeControl.controller, nil, openCodeControl.exit))
	}
	return joined
}

// handBackRetiredOwner releases a retired binding's recorded managed owner by
// exact compare-and-swap when no live controller carried it: for example
// after a manager restart, or a claim that committed in the two-store gap.
func (manager *NativeManager) handBackRetiredOwner(ctx context.Context, bindingID string) error {
	binding, err := manager.store.Get(ctx, bindingID)
	if err != nil {
		return err
	}
	if release := binding.PendingOwnerRelease; release != nil {
		manager.reconcileControlRelease(ctx, *release)
		binding, err = manager.store.Get(ctx, bindingID)
		if err != nil {
			return err
		}
	}
	if binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" || binding.MemberID == "" {
		return nil
	}
	release := store.ControlRelease{MemberID: binding.MemberID, Owner: *binding.ControlOwner}
	if err := manager.store.PrepareControlRelease(ctx, release); err != nil {
		return err
	}
	manager.reconcileControlRelease(ctx, release)
	binding, err = manager.store.Get(ctx, bindingID)
	if err != nil {
		return err
	}
	if binding.PendingOwnerRelease != nil {
		return errors.New("the exact control handback is not yet confirmed")
	}
	return nil
}

// Remove admits an operator's worker.remove v2: a removal with its
// conversation disposition, or, with confirm_upgrade, an upgrade of an
// earlier removal's kept conversation (P3b B4). Admission is the result;
// cleanup proof follows on the control path and shows on worker.inspect.
func (manager *NativeManager) Remove(ctx context.Context, request RemoveRequest) service.Outcome {
	defer manager.singleCommand(request.CommandID)()
	if request.Input.ConfirmUpgrade != nil {
		return manager.upgradeDisposition(ctx, request)
	}
	controlID, err := operatorControlID(request.CommandID)
	if err != nil {
		return failure("invalid_command", "the command identity is invalid")
	}
	options, err := json.Marshal(map[string]string{"conversation": request.Input.Conversation, "confirm": request.Input.Confirm})
	if err != nil {
		return failure("internal_error", "the removal options could not be recorded")
	}
	if existing, found, err := manager.store.BindingControl(ctx, controlID); err != nil {
		return storeFailure(err)
	} else if found {
		if existing.BindingID != request.Input.BindingID || existing.Source != "operator" || !jsonEquivalentBytes(existing.Options, options) {
			return storeFailure(store.ErrCommandConflict)
		}
		return removalOutcome(existing)
	}
	// This early check refuses a stale remove without opening a hold; the
	// authoritative compare is inside AdmitRemoval, after the hold opens.
	binding, err := manager.store.Get(ctx, request.Input.BindingID)
	if err != nil {
		return storeFailure(err)
	}
	if binding.Revision != request.Input.ExpectedRevision {
		return storeFailure(store.ErrRevision)
	}
	expected := request.Input.ExpectedRevision
	if err := manager.admitRemoval(ctx, controlID, binding.ID, "operator", options, &expected); err != nil {
		for _, refusal := range []error{store.ErrCommandConflict, store.ErrRevision, store.ErrNotFound} {
			if errors.Is(err, refusal) {
				return storeFailure(refusal)
			}
		}
		return failure("state_unknown", "the remove could not be admitted")
	}
	control, _, err := manager.store.BindingControl(ctx, controlID)
	if err != nil {
		return storeFailure(err)
	}
	return removalOutcome(control)
}

// upgradeDisposition admits revision n+1 of an earlier removal: archive or
// delete of its exact kept conversation, under the operator's ownership
// revision. The revision's own hold opens first; a replay answers from the
// stored revision without reopening any hold.
func (manager *NativeManager) upgradeDisposition(ctx context.Context, request RemoveRequest) service.Outcome {
	upgrade := request.Input.ConfirmUpgrade
	control, found, err := manager.store.BindingControl(ctx, upgrade.ControlID)
	if err != nil {
		return storeFailure(err)
	}
	if !found || control.BindingID != request.Input.BindingID {
		return storeFailure(store.ErrNotFound)
	}
	if control.Revision != upgrade.Revision+1 {
		holdID := store.ControlRevisionHoldID(upgrade.ControlID, upgrade.Revision+1)
		if err := manager.openHold(ctx, holdID); err != nil {
			return failure("state_unknown", "the upgrade's hold could not be opened")
		}
		control, _, err = manager.store.AdmitDispositionUpgrade(ctx, upgrade.ControlID, upgrade.Revision, upgrade.OwnershipRevision, request.Input.Conversation)
		if err != nil {
			if client := manager.holdClient(); client != nil {
				_, _ = client.ReleaseWorkHold(ctx, holdID)
			}
			switch {
			case errors.Is(err, store.ErrRevision):
				return failure("revision_conflict", "the conversation's ownership or the removal changed; nothing was claimed")
			case errors.Is(err, store.ErrResourceFenced):
				return failure("native_resource_fenced", "the conversation is held by another obligation or owner")
			case errors.Is(err, store.ErrOwnershipNotRecorded), errors.Is(err, store.ErrStoreScopeUnknown):
				return failure(err.Error(), "the conversation's exact ownership was not recorded")
			case errors.Is(err, store.ErrPhase):
				return failure("not_upgradable", err.Error())
			}
			return storeFailure(err)
		}
		return removalOutcome(control)
	}
	control, _, err = manager.store.AdmitDispositionUpgrade(ctx, upgrade.ControlID, upgrade.Revision, upgrade.OwnershipRevision, request.Input.Conversation)
	if err != nil {
		return storeFailure(err)
	}
	return removalOutcome(control)
}

func removalOutcome(control store.BindingControl) service.Outcome {
	return service.Outcome{Terminal: "succeeded", Result: map[string]any{"control_id": control.ControlID, "decision": "admitted", "revision": control.Revision}}
}

// operatorControlID maps a command ID (cmd_ plus 26 characters) to the
// control ID of its remove (ctl_ plus the same characters).
func operatorControlID(commandID string) (string, error) {
	const prefix = "cmd_"
	if len(commandID) != len(prefix)+26 || commandID[:len(prefix)] != prefix {
		return "", errors.New("invalid command ID")
	}
	return "ctl_" + commandID[len(prefix):], nil
}

// closedCreators lists the creators whose link the operator closed as
// unresolved, keyed kind:identity.
func (manager *NativeManager) closedCreators(ctx context.Context, control store.BindingControl) (map[string]bool, error) {
	links, err := manager.store.ObligationLinks(ctx, control.ControlID, control.Revision)
	if err != nil {
		return nil, err
	}
	closed := map[string]bool{}
	for _, link := range links {
		if link.Disposition == "unresolved_by_operator" {
			closed[link.Kind+":"+link.Identity] = true
		}
	}
	return closed, nil
}

// closedWorkerPrerequisite reports whether an operator closed (D9) any of
// the old worker's prerequisites: its controller, process or creators.
func closedWorkerPrerequisite(closed map[string]bool) bool {
	for key := range closed {
		kind, _, _ := strings.Cut(key, ":")
		switch kind {
		case store.ResourceController, store.ResourceProcess, store.ResourceCapturedCreator, store.ResourceLaunchAttempt, store.ResourceReservation:
			return true
		}
	}
	return false
}

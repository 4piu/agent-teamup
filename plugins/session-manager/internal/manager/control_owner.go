package manager

import (
	"context"
	"errors"
	"sync"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type ControlOwnerClient interface {
	InspectControlOwner(context.Context, string, string) (teamup.ControlOwnerResult, error)
	ClaimControlOwner(context.Context, teamup.ClaimControlOwnerRequest) (teamup.ControlOwnerResult, error)
	ReleaseControlOwner(context.Context, string, teamup.ControlOwner) (teamup.ControlOwnerResult, error)
	ManagedContext(string, string, teamup.ControlOwner) teamup.ManagedContext
}

// nativeAcquisition holds this physical acquisition's correlation. It is never
// reconstructed from a binding after a newer control has been retained.
type nativeAcquisition struct {
	manager              *NativeManager
	commandID, bindingID string
	owner                *store.ControlRelease
	context              teamup.ManagedContext
	exit                 nativeExitProof
}

type nativeExitProof struct {
	mu                       sync.Mutex
	verified                 bool
	bindingID, acquisitionID string
	processIdentity          nativeprocess.Identity
	processCaptureAttempted  bool
	processCaptureError      error
}

func (acquisition *nativeAcquisition) claim(ctx context.Context, bindingID, displayName string) error {
	acquisition.bindingID = bindingID
	// Returned native identity must be fenced even if the caller cancelled at
	// the creation boundary. No native input is submitted under this context.
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), persistenceTimeout)
		defer cancel()
	}
	var err error
	acquisition.context, acquisition.owner, err = acquisition.manager.claimControl(ctx, acquisition.commandID, bindingID, displayName)
	return err
}

func (acquisition *nativeAcquisition) close(controller interface {
	Close(context.Context) error
	Done() <-chan struct{}
}) error {
	return acquisition.closeWithHandback(controller, true)
}

func (acquisition *nativeAcquisition) closeWithHandback(controller interface {
	Close(context.Context) error
	Done() <-chan struct{}
}, handback bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), releaseStepTimeout)
	defer cancel()
	if acquisition.bindingID != "" {
		bindingID, acquisitionID := acquisition.bindingID, ""
		acquisition.exit.mu.Lock()
		if acquisition.exit.bindingID == "" {
			acquisition.exit.bindingID = bindingID
		}
		frozenBinding, frozenAcquisition := acquisition.exit.bindingID, acquisition.exit.acquisitionID
		acquisition.exit.mu.Unlock()
		if acquisition.owner != nil {
			bindingID, acquisitionID = acquisition.owner.Owner.BindingID, acquisition.owner.Owner.AcquisitionID
		} else if frozenBinding == bindingID && frozenAcquisition != "" {
			acquisitionID = frozenAcquisition
		} else {
			journal, found, err := acquisition.manager.store.Journal(ctx, acquisition.commandID)
			if err != nil || !found || journal.BindingID != acquisition.bindingID {
				// Stopping is still best effort even when persistence cannot
				// establish the correlation required for proof and handback.
				return errors.Join(errors.New("exact native acquisition evidence is unavailable for cleanup"), err, controller.Close(ctx))
			}
			acquisitionID = store.AcquisitionID(journal)
		}
		acquisition.exit.mu.Lock()
		if acquisition.exit.bindingID != bindingID || (acquisition.exit.acquisitionID != "" && acquisition.exit.acquisitionID != acquisitionID) {
			acquisition.exit.mu.Unlock()
			return errors.Join(errors.New("native cleanup acquisition correlation changed"), controller.Close(ctx))
		}
		acquisition.exit.bindingID, acquisition.exit.acquisitionID = bindingID, acquisitionID
		acquisition.exit.mu.Unlock()
	}
	captured := acquisition.owner
	if !handback {
		captured = nil
	}
	if err := acquisition.manager.closeCapturedNative(ctx, controller, captured, &acquisition.exit); err != nil {
		return err
	}
	if handback && acquisition.bindingID != "" {
		acquisition.manager.ownershipAfterVerifiedExit(acquisition.bindingID, acquisition.commandID, acquisition.owner)
	}
	return nil
}

func (manager *NativeManager) SetControlOwnerClient(client ControlOwnerClient) {
	manager.owners = client
}

func (manager *NativeManager) finishOwnershipError(ctx context.Context, commandID string, err error) service.Outcome {
	terminal := "outcome_unknown"
	var response *teamup.ResponseError
	if errors.As(err, &response) && response.Status >= 400 && response.Status < 500 {
		terminal = "failed"
	}
	return manager.finishFailure(ctx, commandID, terminal, "state_unknown", "native ownership could not be confirmed")
}

func (manager *NativeManager) claimControl(ctx context.Context, commandID, bindingID, displayName string) (teamup.ManagedContext, *store.ControlRelease, error) {
	if manager.owners == nil {
		return teamup.ManagedContext{}, nil, errors.New("native ownership service client is unavailable")
	}
	binding, err := manager.store.Get(ctx, bindingID)
	if err != nil {
		return teamup.ManagedContext{}, nil, err
	}
	if binding.PendingOwnerRelease != nil {
		manager.reconcileControlRelease(ctx, *binding.PendingOwnerRelease)
		binding, err = manager.store.Get(ctx, bindingID)
		if err != nil || binding.PendingOwnerRelease != nil {
			return teamup.ManagedContext{}, nil, errors.New("the prior native ownership handback remains unresolved")
		}
	}
	journal, found, err := manager.store.Journal(ctx, commandID)
	if err != nil || !found {
		return teamup.ManagedContext{}, nil, errors.New("durable acquisition reservation is unavailable")
	}
	acquisitionID := store.AcquisitionID(journal)
	if owner := binding.ControlOwner; owner != nil && owner.ControlMode == "managed" && owner.AcquisitionID == acquisitionID {
		captured := &store.ControlRelease{MemberID: binding.MemberID, Owner: *owner}
		return manager.owners.ManagedContext(binding.SubjectNamespace, binding.NativeLocator, wireOwner(*owner)), captured, nil
	}
	claim := binding.PendingControlClaim
	if claim == nil {
		current, err := manager.owners.InspectControlOwner(ctx, binding.SubjectNamespace, binding.NativeLocator)
		if err != nil {
			return teamup.ManagedContext{}, nil, err
		}
		var revision int64
		if current.Owner != nil {
			revision = current.Owner.Revision
		}
		prepared := store.ControlClaim{CommandID: commandID, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: managedDisplayName(displayName, binding.NativeLocator),
			BindingID: binding.ID, AcquisitionID: acquisitionID, ExpectedRevision: revision}
		binding, err = manager.store.PrepareControlClaim(ctx, prepared)
		if err != nil {
			return teamup.ManagedContext{}, nil, err
		}
		claim = binding.PendingControlClaim
	}
	if claim.AcquisitionID != acquisitionID || claim.NativeExited {
		return teamup.ManagedContext{}, nil, errors.New("another physical acquisition remains unresolved")
	}
	request := teamup.ClaimControlOwnerRequest{SubjectNamespace: claim.SubjectNamespace, SubjectValue: claim.SubjectValue, DisplayName: claim.DisplayName, Description: claim.Description,
		BindingID: claim.BindingID, AcquisitionID: claim.AcquisitionID, ExpectedRevision: claim.ExpectedRevision}
	result, err := manager.owners.ClaimControlOwner(ctx, request)
	if err != nil {
		var response *teamup.ResponseError
		if errors.As(err, &response) && response.Status >= 400 && response.Status < 500 {
			_ = manager.store.ForgetControlClaim(ctx, binding.ID, acquisitionID)
		}
		return teamup.ManagedContext{}, nil, err
	}
	if result.Owner == nil {
		return teamup.ManagedContext{}, nil, errors.New("the ownership service returned no claimed owner")
	}
	owner := storeOwner(*result.Owner)
	release := &store.ControlRelease{MemberID: result.MemberID, Owner: owner}
	if _, err := manager.store.RecordControlOwner(ctx, binding.ID, acquisitionID, result.MemberID, owner); err != nil {
		return teamup.ManagedContext{}, release, err
	}
	return manager.owners.ManagedContext(claim.SubjectNamespace, claim.SubjectValue, *result.Owner), release, nil
}

// ownershipAfterVerifiedExit never substitutes whatever owner is current at
// cleanup time. Pending claim uncertainty also survives a native process exit.
func (manager *NativeManager) ownershipAfterVerifiedExit(bindingID, commandID string, captured *store.ControlRelease) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseStepTimeout)
	defer cancel()
	record, recorded, readErr := manager.store.NativeProcess(ctx, bindingID)
	if readErr != nil {
		return
	}
	if recorded {
		if captured != nil && record.AcquisitionID != captured.Owner.AcquisitionID {
			return
		}
		if captured == nil && record.CommandID != commandID {
			return
		}
		if !record.Exited {
			absent, observeErr := manager.processObserver.Absent(record.Identity)
			if observeErr != nil || !absent {
				return
			}
			if manager.store.MarkNativeProcessExited(ctx, bindingID, record.AcquisitionID) != nil {
				return
			}
		}
	}
	manager.releaseControlAfterNoWriter(ctx, bindingID, commandID, captured)
}

// ownershipBeforeNativeLaunch is used only by a path that never invoked the
// harness. An exited record from an earlier acquisition is irrelevant to that
// proof; the captured core claim still fences delayed handback.
func (manager *NativeManager) ownershipBeforeNativeLaunch(bindingID, commandID string, captured *store.ControlRelease) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseStepTimeout)
	defer cancel()
	manager.releaseControlAfterNoWriter(ctx, bindingID, commandID, captured)
}

func (manager *NativeManager) releaseControlAfterNoWriter(ctx context.Context, bindingID, commandID string, captured *store.ControlRelease) {
	if captured != nil {
		if manager.store.PrepareControlRelease(ctx, *captured) == nil {
			manager.reconcileControlRelease(ctx, *captured)
		}
		return
	}
	journal, found, err := manager.store.Journal(ctx, commandID)
	if err == nil && found {
		_ = manager.store.MarkControlClaimNativeExited(ctx, bindingID, store.AcquisitionID(journal))
		manager.reconcileControlCleanup(ctx)
	}
}

func (manager *NativeManager) reconcileControlRelease(ctx context.Context, release store.ControlRelease) {
	if manager.owners == nil {
		return
	}
	if _, err := manager.owners.ReleaseControlOwner(ctx, release.MemberID, wireOwner(release.Owner)); err == nil {
		_ = manager.store.ConfirmControlRelease(ctx, release)
	}
}

func (manager *NativeManager) reconcileControlCleanup(ctx context.Context) {
	if manager.owners == nil {
		return
	}
	bindings, err := manager.store.ListControlCleanup(ctx)
	if err != nil {
		return
	}
	for _, binding := range bindings {
		if ctx.Err() != nil {
			return
		}
		if release := binding.PendingOwnerRelease; release != nil {
			manager.reconcileControlRelease(ctx, *release)
		}
		claim := binding.PendingControlClaim
		if claim == nil || !claim.NativeExited {
			continue
		}
		current, err := manager.owners.ClaimControlOwner(ctx, teamup.ClaimControlOwnerRequest{
			SubjectNamespace: claim.SubjectNamespace, SubjectValue: claim.SubjectValue, DisplayName: claim.DisplayName,
			Description: claim.Description, BindingID: claim.BindingID, AcquisitionID: claim.AcquisitionID, ExpectedRevision: claim.ExpectedRevision,
		})
		if err != nil {
			// A matching released tuple or a later revision closes the delayed
			// claim window. Mere absence, timeouts and busy presence do not.
			inspected, inspectErr := manager.owners.InspectControlOwner(ctx, claim.SubjectNamespace, claim.SubjectValue)
			if inspectErr == nil && inspected.Owner != nil && (inspected.Owner.Revision > claim.ExpectedRevision+1 ||
				(inspected.Owner.Revision == claim.ExpectedRevision+1 && (inspected.Owner.ControlMode == "byoc" || inspected.Owner.AcquisitionID != claim.AcquisitionID))) {
				_ = manager.store.ForgetControlClaim(ctx, binding.ID, claim.AcquisitionID)
			}
			continue
		}
		if current.Owner == nil {
			continue
		}
		owner := current.Owner
		if owner.BindingID == claim.BindingID && owner.AcquisitionID == claim.AcquisitionID && owner.Revision == claim.ExpectedRevision+1 {
			if owner.ControlMode == "byoc" {
				_ = manager.store.ForgetControlClaim(ctx, binding.ID, claim.AcquisitionID)
				continue
			}
			captured := store.ControlRelease{MemberID: current.MemberID, Owner: storeOwner(*owner)}
			if _, err := manager.store.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, current.MemberID, captured.Owner); err != nil {
				continue
			}
			if manager.store.PrepareControlRelease(ctx, captured) == nil {
				manager.reconcileControlRelease(ctx, captured)
			}
		} else if owner.Revision > claim.ExpectedRevision {
			// The original expected revision can no longer commit a delayed claim.
			_ = manager.store.ForgetControlClaim(ctx, binding.ID, claim.AcquisitionID)
		}
	}
}

func storeOwner(owner teamup.ControlOwner) store.ControlOwner {
	return store.ControlOwner{ControlMode: owner.ControlMode, ServiceID: owner.ServiceID, EnablementRevision: owner.EnablementRevision, BindingID: owner.BindingID, AcquisitionID: owner.AcquisitionID, Revision: owner.Revision}
}
func wireOwner(owner store.ControlOwner) teamup.ControlOwner {
	return teamup.ControlOwner{ControlMode: owner.ControlMode, ServiceID: owner.ServiceID, EnablementRevision: owner.EnablementRevision, BindingID: owner.BindingID, AcquisitionID: owner.AcquisitionID, Revision: owner.Revision}
}

func verifiedNativeClose(ctx context.Context, controller interface {
	Close(context.Context) error
	Done() <-chan struct{}
}) bool {
	return controller.Close(ctx) == nil && channelClosed(controller.Done())
}

func (manager *NativeManager) closeCapturedNative(ctx context.Context, controller interface {
	Close(context.Context) error
	Done() <-chan struct{}
}, captured *store.ControlRelease, proof *nativeExitProof) error {
	if proof == nil {
		proof = &nativeExitProof{}
	}
	proof.mu.Lock()
	defer proof.mu.Unlock()
	if proof.verified {
		if captured != nil {
			manager.ownershipAfterVerifiedExit(captured.Owner.BindingID, "", captured)
		}
		return nil
	}
	if err := controller.Close(ctx); err != nil {
		return err
	}
	if !channelClosed(controller.Done()) {
		return errors.New("native controller termination is unconfirmed")
	}
	if proof.processCaptureAttempted {
		if proof.processCaptureError != nil {
			return proof.processCaptureError
		}
		absent, err := manager.processObserver.Absent(proof.processIdentity)
		if err != nil {
			return err
		}
		if !absent {
			return errors.New("the owned native process group has not terminated")
		}
	}
	bindingID, acquisitionID := proof.bindingID, proof.acquisitionID
	if captured != nil {
		bindingID, acquisitionID = captured.Owner.BindingID, captured.Owner.AcquisitionID
	}
	if bindingID != "" {
		if acquisitionID == "" {
			return errors.New("exact native acquisition correlation remains unconfirmed")
		}
		proofCtx, cancelProof := persistenceContext(ctx)
		defer cancelProof()
		record, recorded, err := manager.store.NativeProcess(proofCtx, bindingID)
		if err != nil {
			return err
		}
		if !recorded {
			if _, native := controller.(interface{ ProcessID() int }); native && !proof.processCaptureAttempted {
				return errors.New("owned native process evidence is unavailable for cleanup")
			}
		} else if record.AcquisitionID != acquisitionID {
			return errors.New("owned native process evidence does not match the captured acquisition")
		} else if !record.Exited {
			absent, observeErr := manager.processObserver.Absent(record.Identity)
			if observeErr != nil {
				return observeErr
			}
			if !absent {
				return errors.New("the owned native process group has not terminated")
			}
			if err := manager.store.MarkNativeProcessExited(proofCtx, bindingID, acquisitionID); err != nil {
				return err
			}
		}
	}
	proof.verified = true
	if captured != nil {
		manager.ownershipAfterVerifiedExit(captured.Owner.BindingID, "", captured)
	}
	return nil
}

// managedDisplayName gives each new managed member a readable default that
// stays distinguishable when several workers share one preset. It only seeds a
// new member; names remain mutable aliases and never identify the worker.
func managedDisplayName(profileID, nativeLocator string) string {
	suffix := nativeLocator
	if len(suffix) > 8 {
		suffix = suffix[:8]
	}
	if suffix == "" {
		return profileID
	}
	return profileID + " " + suffix
}

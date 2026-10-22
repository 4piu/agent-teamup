package manager

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type ControlOwnerClient interface {
	InspectControlOwner(context.Context, string, string) (teamup.ControlOwnerResult, error)
	ClaimControlOwner(context.Context, teamup.ClaimControlOwnerRequest) (teamup.ControlOwnerResult, error)
	ReleaseControlOwner(context.Context, string, teamup.ControlOwner) (teamup.ControlOwnerResult, error)
	ManagedContext(string, string, teamup.ControlOwner, teamup.EffectAuthority) teamup.ManagedContext
}

// nativeAcquisition holds this physical acquisition's correlation. It is never
// reconstructed from a binding after a newer control has been retained.
type nativeAcquisition struct {
	authority            RegisteredBinding
	reservation          *reservationLaunch
	launchAttempt        *store.WorkerLaunchAttempt
	launchOwner          store.ReservationAttempt
	launchError          error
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

func (acquisition *nativeAcquisition) close(controller nativeControllerLifecycle) error {
	return acquisition.closeWithHandback(controller, true)
}

func (acquisition *nativeAcquisition) closeWithHandback(controller nativeControllerLifecycle, handback bool) (result error) {
	defer func() { result = errors.Join(result, acquisition.finishLaunchAttempt()) }()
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
	if registration, ok := client.(BindingRegistrationClient); ok {
		manager.registrationClient = registration
	}
	if recovery, ok := client.(RecoveryAuthorityClient); ok {
		manager.recoveryAuthorities = recovery
	}
	if holds, ok := client.(WorkHoldClient); ok {
		manager.holds = &workHolds{client: holds}
	}
}

func (manager *NativeManager) finishOwnershipError(ctx context.Context, commandID string, err error) service.Outcome {
	var registration *registrationFailure
	if errors.As(err, &registration) {
		outcome := registrationOutcome(registration)
		return manager.finishFailure(ctx, commandID, outcome.Terminal, outcome.Code, outcome.Summary)
	}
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
	authority, err := manager.commandEffectAuthority(ctx, commandID)
	if err != nil {
		return teamup.ManagedContext{}, nil, err
	}
	acquisitionID := store.AcquisitionID(journal)
	if owner := binding.ControlOwner; owner != nil && owner.ControlMode == "managed" && owner.AcquisitionID == acquisitionID {
		captured := &store.ControlRelease{MemberID: binding.MemberID, Owner: *owner}
		return manager.owners.ManagedContext(binding.SubjectNamespace, binding.NativeLocator, wireOwner(*owner), authority), captured, nil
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
		} else if prior := binding.ControlOwner; prior != nil && prior.ControlMode == "byoc" {
			// Clear preserves this member's ownership sequence while changing
			// its native subject. The new subject has no inspector row yet.
			revision = prior.Revision
		}
		prepared := store.ControlClaim{CommandID: commandID, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: managedDisplayName(displayName, binding.SubjectNamespace, binding.NativeLocator),
			BindingID: binding.ID, AcquisitionID: acquisitionID, ExpectedRevision: revision, EffectEpoch: authority.Epoch}
		if details, ok := manager.memberDetails.Load(commandID); ok {
			if name := details.(operations.MemberDetails).DisplayName; name != nil {
				prepared.DisplayName = *name
			}
			prepared.Description = details.(operations.MemberDetails).Description
		}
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
		BindingID: claim.BindingID, AcquisitionID: claim.AcquisitionID, ExpectedRevision: claim.ExpectedRevision,
		EffectAuthority: teamup.EffectAuthority{CommandID: claim.CommandID, Epoch: claim.EffectEpoch}}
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
	registration, err := manager.store.BindingRegistration(ctx, binding.ID)
	if err != nil || result.MemberEpoch == nil {
		return teamup.ManagedContext{}, release, errors.Join(errors.New("claimed membership epoch was not recorded"), err)
	}
	if err = manager.store.RecordBindingRegistration(ctx, binding.ID, registration.Origin, result.MemberID, *result.MemberEpoch); err != nil {
		return teamup.ManagedContext{}, release, err
	}
	if _, err := manager.store.RecordControlOwner(ctx, binding.ID, acquisitionID, result.MemberID, owner); err != nil {
		return teamup.ManagedContext{}, release, err
	}
	return manager.owners.ManagedContext(claim.SubjectNamespace, claim.SubjectValue, *result.Owner, authority), release, nil
}

// ownershipAfterVerifiedExit never substitutes whatever owner is current at
// cleanup time. Pending claim uncertainty also survives a native process exit.
func (manager *NativeManager) ownershipAfterVerifiedExit(bindingID, commandID string, captured *store.ControlRelease) {
	// An acquisition may end here; release its hold once nothing refers to it.
	defer manager.sweepQuietly()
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
	// An acquisition may end here; release its hold once nothing refers to it.
	defer manager.sweepQuietly()
	if captured != nil {
		binding, err := manager.store.Get(ctx, bindingID)
		if err != nil {
			return
		}
		if claim := binding.PendingControlClaim; claim != nil && claim.AcquisitionID == captured.Owner.AcquisitionID {
			// A core claim may have succeeded while its local link/owner write
			// failed. Keep that exact replay obligation, including the proof
			// that its writer stopped, before attempting the handback.
			if manager.store.MarkControlClaimNativeExited(ctx, bindingID, claim.AcquisitionID) == nil {
				manager.reconcileControlCleanup(ctx)
			}
			return
		}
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
	// An acquisition may end here; release its hold once nothing refers to it.
	defer manager.sweepQuietly()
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
		manager.reconcileBindingControlCleanup(ctx, binding)
	}
}

func (manager *NativeManager) reconcileBindingControlCleanup(ctx context.Context, binding store.Binding) {
	// An acquisition may end here; release its hold once nothing refers to it.
	defer manager.sweepQuietly()
	if manager.owners == nil {
		return
	}
	if release := binding.PendingOwnerRelease; release != nil {
		manager.reconcileControlRelease(ctx, *release)
	}
	claim := binding.PendingControlClaim
	if claim == nil || !claim.NativeExited {
		return
	}
	current, err := manager.owners.ClaimControlOwner(ctx, teamup.ClaimControlOwnerRequest{
		SubjectNamespace: claim.SubjectNamespace, SubjectValue: claim.SubjectValue, DisplayName: claim.DisplayName,
		Description: claim.Description, BindingID: claim.BindingID, AcquisitionID: claim.AcquisitionID, ExpectedRevision: claim.ExpectedRevision,
		EffectAuthority: teamup.EffectAuthority{CommandID: claim.CommandID, Epoch: claim.EffectEpoch},
	})
	if err != nil {
		link, linkErr := manager.store.BindingRegistration(ctx, binding.ID)
		if linkErr != nil || link.MemberID == "" {
			// Subject lookup can see a replacement incarnation. Without
			// the original link it cannot discharge this exact replay.
			return
		}
		// A matching released tuple or a later revision closes the delayed
		// claim window. Mere absence, timeouts and busy presence do not.
		inspected, inspectErr := manager.owners.InspectControlOwner(ctx, claim.SubjectNamespace, claim.SubjectValue)
		if inspectErr == nil && inspected.Owner != nil && (inspected.Owner.Revision > claim.ExpectedRevision+1 ||
			(inspected.Owner.Revision == claim.ExpectedRevision+1 && (inspected.Owner.ControlMode == "byoc" || inspected.Owner.AcquisitionID != claim.AcquisitionID))) {
			_ = manager.store.ForgetControlClaim(ctx, binding.ID, claim.AcquisitionID)
		}
		return
	}
	if current.Owner == nil {
		return
	}
	owner := current.Owner
	if owner.BindingID == claim.BindingID && owner.AcquisitionID == claim.AcquisitionID && owner.Revision == claim.ExpectedRevision+1 {
		// This is the exact claim's replay, never an incarnation selected by
		// subject. Repair its local link before clearing the durable claim.
		registration, linkErr := manager.store.BindingRegistration(ctx, binding.ID)
		if linkErr != nil || current.MemberEpoch == nil {
			return
		}
		if linkErr = manager.store.RecordBindingRegistration(ctx, binding.ID, registration.Origin, current.MemberID, *current.MemberEpoch); linkErr != nil {
			return
		}
		if owner.ControlMode == "byoc" {
			_ = manager.store.ForgetControlClaim(ctx, binding.ID, claim.AcquisitionID)
			return
		}
		captured := store.ControlRelease{MemberID: current.MemberID, Owner: storeOwner(*owner)}
		if _, err := manager.store.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, current.MemberID, captured.Owner); err != nil {
			return
		}
		if manager.store.PrepareControlRelease(ctx, captured) == nil {
			manager.reconcileControlRelease(ctx, captured)
		}
	} else if owner.Revision > claim.ExpectedRevision {
		// The original expected revision can no longer commit a delayed claim.
		if link, err := manager.store.BindingRegistration(ctx, binding.ID); err == nil && link.MemberID != "" {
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

func verifiedNativeClose(ctx context.Context, controller nativeControllerLifecycle) bool {
	return controller.Close(ctx) == nil && channelClosed(controller.Done())
}

func (manager *NativeManager) closeCapturedNative(ctx context.Context, controller nativeControllerLifecycle, captured *store.ControlRelease, proof *nativeExitProof) error {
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

// holdMemberDetails makes a spawn or enroll command's requested member
// details available to its claim while the command runs. A manager restart
// before the claim is prepared loses them, and the member keeps the default
// name; once prepared, the claim persists them.
func (manager *NativeManager) holdMemberDetails(commandID string, details operations.MemberDetails) func() {
	if details.DisplayName == nil && details.Description == nil {
		return func() {}
	}
	manager.memberDetails.Store(commandID, details)
	return func() { manager.memberDetails.Delete(commandID) }
}

// harnessNames are the apps' own names, for the default member name of a
// worker started without a preset (owner, 2026-10-14: not "direct").
var harnessNames = map[string]string{
	"codex": "Codex", "claude": "Claude", "copilot": "Copilot", "opencode": "OpenCode", "cursor": "Cursor", "pi": "Pi",
}

// managedDisplayName gives each new managed member a readable default that
// stays distinguishable when several workers share one preset or app: the
// preset name, or the app's name when there is no preset. It only seeds a
// new member; names remain mutable aliases and never identify the worker.
func managedDisplayName(profileID, subjectNamespace, nativeLocator string) string {
	if profileID == directProfileID {
		app, _, _ := strings.Cut(subjectNamespace, "/")
		if name, known := harnessNames[app]; known {
			app = name
		}
		profileID = app
	}
	suffix := nativeLocator
	if len(suffix) > 8 {
		suffix = suffix[:8]
	}
	if suffix == "" {
		return profileID
	}
	return profileID + " " + suffix
}

// commandEffectAuthority is the command's identity and the core effect epoch
// its journal captured at dispatch. A command the core issued no epoch for
// has no authority to carry into a room effect, so the effect is refused.
func (manager *NativeManager) commandEffectAuthority(ctx context.Context, commandID string) (teamup.EffectAuthority, error) {
	epoch, found, err := manager.store.CoreAuthorityEpoch(ctx, commandID)
	if err != nil {
		return teamup.EffectAuthority{}, localRegistrationError(err)
	}
	if !found || epoch < 1 {
		return teamup.EffectAuthority{}, &registrationStateError{cause: errors.New("the command has no core effect authority"), code: "effect_authority_missing"}
	}
	return teamup.EffectAuthority{CommandID: commandID, Epoch: epoch}, nil
}

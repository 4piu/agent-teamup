package manager

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (manager *NativeManager) enrollOpenCode(ctx context.Context, request EnrollRequest, profile config.Profile) (outcome service.Outcome) {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	if !managedopencode.ValidSessionID(request.Input.NativeConversationID) {
		return failure("context_mismatch", "the exact OpenCode conversation ID is invalid")
	}
	profile, err := prepareRuntime(ctx, manager.openCodeRuntime, profile)
	if err != nil {
		return failure("setup_required", openCodeSetupSummary(err, "the pinned OpenCode executable and Teamup project plugin are required"))
	}
	defer func() { outcome = acquisition.settleReservation(ctx, outcome) }()
	if err = acquisition.beginReservation(ctx, store.BindingReservationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.enroll", ProfileID: request.Input.ProfileID, AdapterID: managedopencode.AdapterID, SubjectNamespace: managedopencode.SubjectNamespace, NativeLocator: request.Input.NativeConversationID}); err != nil {
		return storeFailure(err)
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.openCodeRuntime.Launch(launchCtx, acquisition.authority, profile)
	acquisition.launchError = err
	cancelLaunch()
	launchErr := err
	retained := false
	defer func() {
		if !retained && controller != nil {
			acquisition.close(controller)
		}
	}()
	if err = acquisition.captureProcess(controller); err != nil {
		return failure("process_observation_failed", err.Error())
	}
	if launchErr != nil || controller == nil {
		return failure("provider_unavailable", "the owned OpenCode service could not be started")
	}
	resolveCtx, cancelResolve := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.GetSession(resolveCtx, request.Input.NativeConversationID)
	cancelResolve()
	if err != nil {
		if errors.Is(err, managedopencode.ErrSessionNotFound) {
			return failure("context_mismatch", "the exact OpenCode conversation was not found")
		}
		return failure("provider_unavailable", "the exact OpenCode conversation could not be read")
	}
	profile.Model, profile.ReasoningEffort = "", ""
	if session.Model != nil {
		profile.Model = session.Model.ProviderID + "/" + session.Model.ID
		profile.ReasoningEffort = session.Model.Variant
	}
	if request.Input.Model != nil && (session.Model == nil || *request.Input.Model != profile.Model) ||
		request.Input.ReasoningEffort != nil && (session.Model == nil || *request.Input.ReasoningEffort != profile.ReasoningEffort) {
		return failure("unsupported_configuration", "the requested settings differ from the exact OpenCode conversation")
	}
	snapshot, err := encodeCodexProfileSnapshot(profile, "", manager.openCodeNativeStore())
	if err != nil {
		return failure("internal_error", "the adopted OpenCode worker profile could not be recorded")
	}
	requested := requestedOpenCodeSettings(profile)
	binding, journal, replay, err := manager.createEnroll(ctx, store.EnrollRequest{
		ReservedBindingID: acquisition.reservation.reservation.BindingID, ReservationAttempt: acquisition.reservation.attempt,
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: managedopencode.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: managedopencode.SubjectNamespace,
		ProfileSnapshot:  snapshot, NativeLocator: session.ID, RequestedSettings: requested,
		ServiceContext: manager.currentStoreServiceContext(),
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, "worker.enroll", "")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "internal_error", "the OpenCode resume boundary could not be recorded")
	}
	readCtx, cancelRead := boundedContext(ctx, controllerStartupTimeout)
	loaded, err := controller.GetSession(readCtx, session.ID)
	cancelRead()
	if err != nil || loaded.ID != session.ID {
		return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "context_mismatch", "the selected OpenCode conversation could not be loaded exactly")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact OpenCode enrollment load could not be recorded")
	}
	correlation := "opencode-enroll:" + request.CommandID
	if err = manager.store.RecordCorrelation(ctx, request.CommandID, "resume_observed", "onboarding_requested", correlation); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode enrollment attachment boundary could not be recorded")
	}
	attachCtx, cancelAttach := boundedContext(ctx, proxyHandshakeTimeout)
	attachment, err := controller.AttachManaged(attachCtx, session.ID, acquisition.context)
	cancelAttach()
	if err != nil {
		return manager.finishAttachFailure(ctx, request.CommandID, err, "the Teamup OpenCode enrollment attachment outcome is unknown")
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	err = manager.store.RecordMemberEvidence(persistCtx, request.CommandID, attachment.MemberID)
	cancelPersist()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the enrolled OpenCode member evidence could not be durably recorded")
	}
	effective := effectiveOpenCodeSettings(loaded, profile)
	persistCtx, cancelPersist = persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &attachment.MemberID, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	manager.retainOpenCodeControl(done.ID, &managedOpenCodeControl{controller: controller, owner: acquisition.owner, exit: &acquisition.exit})
	retained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) spawnOpenCode(ctx context.Context, request SpawnRequest, profile config.Profile) (outcome service.Outcome) {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	profile, err := prepareRuntime(ctx, manager.openCodeRuntime, profile)
	if err != nil {
		return failure("setup_required", openCodeSetupSummary(err, "the pinned OpenCode executable and Teamup project plugin are required"))
	}
	model, err := openCodeModel(profile)
	if err != nil {
		return failure("setup_required", "the OpenCode model profile is invalid")
	}
	defer func() { outcome = acquisition.settleReservation(ctx, outcome) }()
	if err = acquisition.beginReservation(ctx, store.BindingReservationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.spawn", ProfileID: request.Input.ProfileID, AdapterID: managedopencode.AdapterID, SubjectNamespace: managedopencode.SubjectNamespace}); err != nil {
		return storeFailure(err)
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.openCodeRuntime.Launch(launchCtx, acquisition.authority, profile)
	acquisition.launchError = err
	cancelLaunch()
	launchErr := err
	retained := false
	defer func() {
		if !retained && controller != nil {
			acquisition.close(controller)
		}
	}()
	catalogCtx, cancelCatalog := boundedContext(ctx, configurationStepTimeout)
	if err = acquisition.captureProcess(controller); err != nil {
		return failure("process_observation_failed", err.Error())
	}
	if launchErr != nil || controller == nil {
		return failure("provider_unavailable", "the owned OpenCode service could not be started")
	}
	models, catalogErr := controller.ListModels(catalogCtx)
	cancelCatalog()
	if catalogErr != nil {
		return failure("provider_unavailable", "the OpenCode model catalog could not be validated before creation")
	}
	if !supportsOpenCodeSpawnModel(models, profile.Model, profile.ReasoningEffort) {
		return failure("unsupported_configuration", "the OpenCode model and effort are not jointly supported")
	}

	snapshot, err := encodeCodexProfileSnapshot(profile, "", manager.openCodeNativeStore())
	if err != nil {
		return failure("internal_error", "the OpenCode worker profile could not be recorded")
	}
	binding, journal, replay, err := manager.createSpawn(ctx, store.SpawnRequest{
		ReservedBindingID: acquisition.reservation.reservation.BindingID, ReservationAttempt: acquisition.reservation.attempt,
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: managedopencode.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: managedopencode.SubjectNamespace, ProfileSnapshot: snapshot,
		ServiceContext: manager.currentStoreServiceContext(),
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, "worker.spawn", "")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the OpenCode creation boundary could not be recorded")
	}
	createCtx, cancelCreate := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.CreateSession(createCtx, managedopencode.CreateOptions{Title: "Teamup managed worker", Model: model})
	cancelCreate()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode conversation creation outcome is unknown")
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	err = manager.store.SetNativeIdentity(persistCtx, request.CommandID, managedopencode.SubjectNamespace, session.ID)
	cancelPersist()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the created OpenCode conversation could not be durably recorded")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if !sameOpenCodeModel(session.Model, model) {
		return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "OpenCode did not preserve the requested model and native variant")
	}
	correlation := "opencode-attach:" + request.CommandID
	if err = manager.store.RecordCorrelation(ctx, request.CommandID, "native_identity_recorded", "onboarding_requested", correlation); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode attachment boundary could not be recorded")
	}
	attachCtx, cancelAttach := boundedContext(ctx, proxyHandshakeTimeout)
	attachment, err := controller.AttachManaged(attachCtx, session.ID, acquisition.context)
	cancelAttach()
	if err != nil {
		return manager.finishAttachFailure(ctx, request.CommandID, err, "the Teamup OpenCode attachment outcome is unknown")
	}
	persistCtx, cancelPersist = persistenceContext(ctx)
	err = manager.store.RecordMemberEvidence(persistCtx, request.CommandID, attachment.MemberID)
	cancelPersist()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode member evidence could not be durably recorded")
	}
	effective := effectiveOpenCodeSettings(session, profile)
	persistCtx, cancelPersist = persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &attachment.MemberID, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	manager.retainOpenCodeControl(done.ID, &managedOpenCodeControl{controller: controller, owner: acquisition.owner, exit: &acquisition.exit})
	retained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func supportsOpenCodeSpawnModel(models []managedopencode.ModelOption, model, effort string) bool {
	for _, option := range models {
		if option.Model != model {
			continue
		}
		if effort == "" {
			// Default: no variant is sent, so every enabled model is usable.
			return true
		}
		for _, variant := range option.Variants {
			if variant == effort {
				return true
			}
		}
	}
	return false
}

func (manager *NativeManager) acquireOpenCode(ctx context.Context, request MutationRequest) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	binding, journal, replay, err := manager.reserveMutation(ctx, request)
	if err != nil {
		return storeFailure(err)
	}
	if replay || journal.Terminal != "" {
		return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	fresh := binding.NativeLocator == ""
	if err = acquisition.registerBinding(ctx, binding.ID); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	profile, err := decodeOpenCodeProfileSnapshot(binding.ProfileSnapshot)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the stored OpenCode worker profile is invalid")
	}
	profile.Workspace = manager.config.Workspace
	if fresh {
		profile = clearedProfile(profile, binding)
	} else {
		profile.Model, profile.ReasoningEffort = "", ""
	}
	profile, err = prepareRuntime(ctx, manager.openCodeRuntime, profile)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", openCodeSetupSummary(err, "the pinned OpenCode executable and Teamup project plugin are unavailable"))
	}
	if err = acquisition.beforeLaunch(ctx, false); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.openCodeRuntime.Launch(launchCtx, acquisition.authority, profile)
	acquisition.launchError = err
	cancelLaunch()
	if controller != nil {
		if captureErr := acquisition.recordProcess(ctx, binding.ID, controller); captureErr != nil {
			_ = acquisition.close(controller)
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", captureErr.Error())
		}
	}
	if err != nil {
		if controller != nil {
			_ = acquisition.close(controller)
		} else {
			_ = acquisition.finishLaunchAttempt()
		}
		return acquisition.finishLaunchFailure(ctx, "the owned OpenCode service could not be started")
	}
	retained := false
	defer func() {
		if !retained {
			acquisition.close(controller)
		}
	}()
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	if fresh {
		model, modelErr := openCodeModel(profile)
		if modelErr != nil {
			return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", modelErr.Error())
		}
		createCtx, cancelCreate := boundedContext(ctx, controllerStartupTimeout)
		session, createErr := controller.CreateSession(createCtx, managedopencode.CreateOptions{Title: "Teamup managed worker", Model: model})
		cancelCreate()
		if createErr != nil {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", createErr.Error())
		}
		binding.NativeLocator = session.ID
		if err = manager.recordFreshIdentity(ctx, request.CommandID, binding.SubjectNamespace, binding.NativeLocator); err != nil {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", err.Error())
		}
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the OpenCode resume boundary could not be recorded")
	}
	readCtx, cancelRead := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.GetSession(readCtx, binding.NativeLocator)
	cancelRead()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the pinned OpenCode conversation could not be loaded")
	}
	if session.Location.Directory != profile.Workspace {
		// OpenCode retains the original native session directory across a room
		// move. Its move request can be queued, so acceptance is not success:
		// settle it and verify both the exact ID and effective directory before
		// any model change or Teamup attachment.
		moveCtx, cancelMove := boundedContext(ctx, controllerStartupTimeout)
		moveErr := controller.MoveSession(moveCtx, binding.NativeLocator, profile.Workspace)
		cancelMove()
		idleCtx, cancelIdle := boundedContext(ctx, controllerStartupTimeout)
		idleErr := controller.WaitIdle(idleCtx, binding.NativeLocator)
		cancelIdle()
		if idleErr != nil {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "context_mismatch", "the pinned OpenCode conversation's move to the current room did not settle; inspect its native directory before retrying")
		}
		verifyCtx, cancelVerify := boundedContext(ctx, controllerStartupTimeout)
		moved, verifyErr := controller.GetSession(verifyCtx, binding.NativeLocator)
		cancelVerify()
		if verifyErr != nil || moved.ID != binding.NativeLocator || moved.Location.Directory != profile.Workspace {
			if moveErr != nil {
				return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "context_mismatch", "OpenCode did not confirm the native move request; inspect the pinned conversation's directory before retrying")
			}
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "context_mismatch", "the pinned OpenCode conversation's directory could not be verified in the current room")
		}
		session = moved
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact OpenCode resume result could not be recorded")
	}
	attachCtx, cancelAttach := boundedContext(ctx, proxyHandshakeTimeout)
	attachment, err := controller.AttachManaged(attachCtx, binding.NativeLocator, acquisition.context)
	cancelAttach()
	if err != nil {
		return manager.finishAttachFailure(ctx, request.CommandID, err, "the Teamup OpenCode reattachment outcome is unknown")
	}
	if attachment.MemberID != binding.MemberID {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the pinned OpenCode conversation recovered a different Teamup member")
	}
	effective := effectiveOpenCodeSettings(session, profile)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &attachment.MemberID, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	manager.retainOpenCodeControl(done.ID, &managedOpenCodeControl{controller: controller, owner: acquisition.owner, exit: &acquisition.exit})
	retained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) releaseOpenCode(ctx context.Context, request MutationRequest) service.Outcome {
	retryIdle := false
	prior, priorErr := manager.store.Get(ctx, request.Input.BindingID)
	if priorErr == nil && prior.LastFailure != nil && prior.LastFailure.Code == "delivery_drain_incomplete" {
		manager.mu.Lock()
		retained := manager.openCodeControls[prior.ID]
		manager.mu.Unlock()
		if retained != nil && !channelClosed(retained.controller.Done()) {
			observeCtx, cancelObserve := boundedContext(ctx, releaseStepTimeout)
			active, observeErr := retained.controller.SessionActive(observeCtx, prior.NativeLocator)
			cancelObserve()
			retryIdle = observeErr == nil && !active
		}
	}
	binding, journal, replay, err := manager.store.Reserve(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision,
		ReleaseIdleObserved: retryIdle,
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay || journal.Terminal != "" {
		return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	manager.mu.Lock()
	control := manager.openCodeControls[binding.ID]
	manager.mu.Unlock()
	if control == nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned OpenCode service handle is unavailable")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "drain_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the OpenCode drain boundary could not be recorded")
	}
	drainCtx, cancelDrain := boundedContext(ctx, releaseStepTimeout)
	err = control.controller.DrainManaged(drainCtx, binding.NativeLocator)
	cancelDrain()
	if err != nil {
		return manager.finishOpenCodeDrainFailure(ctx, request.CommandID, binding.NativeLocator, control.controller)
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_requested", "drain_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode drain result could not be recorded")
	}
	idleCtx, cancelIdle := boundedContext(ctx, releaseStepTimeout)
	err = control.controller.WaitIdle(idleCtx, binding.NativeLocator)
	cancelIdle()
	if err != nil {
		return manager.finishOpenCodeDrainFailure(ctx, request.CommandID, binding.NativeLocator, control.controller)
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_observed", "controller_stop_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the OpenCode controller stop boundary could not be recorded")
	}
	closeCtx, cancelClose := boundedContext(ctx, releaseStepTimeout)
	err = manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned OpenCode service shutdown could not be established")
	}
	manager.mu.Lock()
	delete(manager.openCodeControls, binding.ID)
	manager.mu.Unlock()
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) finishOpenCodeDrainFailure(ctx context.Context, commandID, sessionID string, controller OpenCodeController) service.Outcome {
	turn := "unknown"
	observeCtx, cancelObserve := persistenceContext(ctx)
	active, observeErr := controller.SessionActive(observeCtx, sessionID)
	cancelObserve()
	if observeErr == nil {
		turn = "idle"
		if active {
			turn = "working"
		}
	}
	return manager.finishFailurePatch(ctx, commandID, "failed", "delivery_drain_incomplete", "the OpenCode plugin drain or native idle release did not complete; its controller is retained, input may remain fenced, and explicit release retry can finish cleanup", store.Patch{TurnState: &turn})
}

func effectiveOpenCodeSettings(session managedopencode.Session, profile config.Profile) store.Settings {
	var modelPointer, effortPointer *string
	var model, effort string
	if session.Model != nil {
		model = session.Model.ProviderID + "/" + session.Model.ID
		modelPointer = &model
		if variant := canonicalOpenCodeVariant(session.Model.Variant); variant != "" {
			effort = variant
			effortPointer = &effort
		} else {
			effortPointer = nil
		}
	}
	sandbox := profile.Sandbox
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	return store.Settings{Model: modelPointer, ReasoningEffort: effortPointer, Sandbox: &sandbox, ObservedAt: &observed}
}

func requestedOpenCodeSettings(profile config.Profile) store.Settings {
	model, effort, sandbox := profile.Model, profile.ReasoningEffort, profile.Sandbox
	var effortPointer *string
	if effort != "" {
		effortPointer = &effort
	}
	return store.Settings{Model: textPointer(model), ReasoningEffort: effortPointer, Sandbox: &sandbox}
}

func sameOpenCodeModel(observed, requested *managedopencode.ModelRef) bool {
	return observed != nil && requested != nil && observed.ProviderID == requested.ProviderID && observed.ID == requested.ID &&
		canonicalOpenCodeVariant(observed.Variant) == canonicalOpenCodeVariant(requested.Variant)
}

// OpenCode may report an omitted variant as "default" in the native session.
// Teamup's Default setting deliberately sends no variant, so both native
// representations describe the same selection. Named variants remain exact
// and are never substituted.
func canonicalOpenCodeVariant(variant string) string {
	if variant == "default" {
		return ""
	}
	return variant
}

func decodeOpenCodeProfileSnapshot(raw json.RawMessage) (config.Profile, error) {
	var snapshot profileSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Profile.Adapter != config.OpenCodeAdapterID {
		return config.Profile{}, errors.New("invalid stored OpenCode profile snapshot")
	}
	return snapshot.Profile, nil
}

// finishAttachFailure ends a start whose managed attach failed. A typed connect_failed or identity_mismatch reply from the
// plugin is a definite failure (a failed start the owner can remove; the UI shows its code as K4); anything else, such as an
// opaque HTTP 500, stays an unknown outcome with the caller's text.
func (manager *NativeManager) finishAttachFailure(ctx context.Context, commandID string, err error, unknownSummary string) service.Outcome {
	var attach *managedopencode.AttachError
	if errors.As(err, &attach) {
		return manager.finishFailure(ctx, commandID, "failed", "connect_failed", "OpenCode started but did not connect to Teamup")
	}
	return manager.finishFailure(ctx, commandID, "outcome_unknown", "state_unknown", unknownSummary)
}

// ErrOpenCodePluginStale is returned by Prepare when the project's Teamup-owned OpenCode plugin does not match this
// bundle. The manager never rewrites an owner's project file: an install or upgrade refreshes it, or the owner runs
// "teamup connector opencode install" in the project.
var ErrOpenCodePluginStale = errors.New("the Teamup OpenCode project plugin is out of date")

func openCodeSetupSummary(err error, fallback string) string {
	if errors.Is(err, ErrOpenCodePluginStale) {
		return "the Teamup OpenCode project plugin is out of date; run 'teamup connector opencode install' in the project, or reinstall Teamup"
	}
	return fallback
}

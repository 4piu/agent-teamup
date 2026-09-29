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

func (manager *NativeManager) enrollOpenCode(ctx context.Context, request EnrollRequest, profile config.Profile) service.Outcome {
	if !managedopencode.ValidSessionID(request.Input.NativeConversationID) {
		return failure("context_mismatch", "the exact OpenCode conversation ID is invalid")
	}
	profile, err := manager.openCodeRuntime.Prepare(profile)
	if err != nil {
		return failure("setup_required", "the pinned OpenCode executable and Teamup project plugin are required")
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.openCodeRuntime.Launch(launchCtx, profile)
	cancelLaunch()
	if err != nil {
		return failure("provider_unavailable", "the owned OpenCode service could not be started")
	}
	retained := false
	defer func() {
		if !retained {
			closeCtx, cancel := boundedContext(context.Background(), releaseStepTimeout)
			_ = controller.Close(closeCtx)
			cancel()
		}
	}()
	resolveCtx, cancelResolve := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.GetSession(resolveCtx, request.Input.NativeConversationID)
	cancelResolve()
	if err != nil {
		if errors.Is(err, managedopencode.ErrSessionNotFound) {
			return failure("context_mismatch", "the exact OpenCode conversation was not found")
		}
		return failure("provider_unavailable", "the exact OpenCode conversation could not be read")
	}
	if session.Model == nil {
		return failure("context_mismatch", "the selected OpenCode conversation has no native model setting")
	}
	selectedModel := session.Model.ProviderID + "/" + session.Model.ID
	if request.Input.Model != nil && *request.Input.Model != selectedModel ||
		request.Input.ReasoningEffort != nil && *request.Input.ReasoningEffort != session.Model.Variant {
		return failure("unsupported_configuration", "the requested settings differ from the exact OpenCode conversation")
	}
	profile.Model = selectedModel
	profile.ReasoningEffort = session.Model.Variant
	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return failure("internal_error", "the adopted OpenCode worker profile could not be recorded")
	}
	requested := requestedOpenCodeSettings(profile)
	binding, journal, replay, err := manager.store.CreateEnroll(ctx, store.EnrollRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: managedopencode.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: managedopencode.SubjectNamespace,
		ProfileSnapshot:  snapshot, NativeLocator: session.ID, RequestedSettings: requested,
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, "worker.enroll", "")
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
	attachment, err := controller.Attach(attachCtx, session.ID)
	cancelAttach()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Teamup OpenCode enrollment attachment outcome is unknown")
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
	manager.retainOpenCodeControl(done.ID, &managedOpenCodeControl{controller: controller})
	retained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) spawnOpenCode(ctx context.Context, request SpawnRequest, profile config.Profile) service.Outcome {
	profile, err := manager.openCodeRuntime.Prepare(profile)
	if err != nil {
		return failure("setup_required", "the pinned OpenCode executable and Teamup project plugin are required")
	}
	model, err := openCodeModel(profile)
	if err != nil {
		return failure("setup_required", "the OpenCode model profile is invalid")
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.openCodeRuntime.Launch(launchCtx, profile)
	cancelLaunch()
	if err != nil {
		return failure("provider_unavailable", "the owned OpenCode service could not be started")
	}
	retained := false
	defer func() {
		if !retained {
			closeCtx, cancel := boundedContext(context.Background(), releaseStepTimeout)
			_ = controller.Close(closeCtx)
			cancel()
		}
	}()
	catalogCtx, cancelCatalog := boundedContext(ctx, configurationStepTimeout)
	models, catalogErr := controller.ListModels(catalogCtx)
	cancelCatalog()
	if catalogErr != nil {
		return failure("provider_unavailable", "the OpenCode model catalog could not be validated before creation")
	}
	if !supportsOpenCodeSpawnModel(models, profile.Model, profile.ReasoningEffort) {
		return failure("unsupported_configuration", "the OpenCode model and effort are not jointly supported")
	}

	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return failure("internal_error", "the OpenCode worker profile could not be recorded")
	}
	binding, journal, replay, err := manager.store.CreateSpawn(ctx, store.SpawnRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: managedopencode.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: managedopencode.SubjectNamespace, ProfileSnapshot: snapshot,
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, "worker.spawn", "")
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
	if !sameOpenCodeModel(session.Model, model) {
		return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "OpenCode did not preserve the requested model and native variant")
	}
	correlation := "opencode-attach:" + request.CommandID
	if err = manager.store.RecordCorrelation(ctx, request.CommandID, "native_identity_recorded", "onboarding_requested", correlation); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode attachment boundary could not be recorded")
	}
	attachCtx, cancelAttach := boundedContext(ctx, proxyHandshakeTimeout)
	attachment, err := controller.Attach(attachCtx, session.ID)
	cancelAttach()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Teamup OpenCode attachment outcome is unknown")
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
	manager.retainOpenCodeControl(done.ID, &managedOpenCodeControl{controller: controller})
	retained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func supportsOpenCodeSpawnModel(models []managedopencode.ModelOption, model, effort string) bool {
	for _, option := range models {
		if option.Model != model {
			continue
		}
		if effort == "" {
			return len(option.Variants) == 0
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
	binding, journal, replay, err := manager.store.Reserve(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision,
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay || journal.Terminal != "" {
		return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	profile, err := decodeOpenCodeProfileSnapshot(binding.ProfileSnapshot)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the stored OpenCode worker profile is invalid")
	}
	profile.Workspace = manager.config.Workspace
	if binding.RequestedSettings.Model == nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the stored OpenCode settings are incomplete")
	}
	profile.Model = *binding.RequestedSettings.Model
	profile.ReasoningEffort = ""
	if binding.RequestedSettings.ReasoningEffort != nil {
		profile.ReasoningEffort = *binding.RequestedSettings.ReasoningEffort
	}
	profile, err = manager.openCodeRuntime.Prepare(profile)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", "the pinned OpenCode executable and Teamup project plugin are unavailable")
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.openCodeRuntime.Launch(launchCtx, profile)
	cancelLaunch()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the owned OpenCode service could not be started")
	}
	retained := false
	defer func() {
		if !retained {
			closeCtx, cancel := boundedContext(context.Background(), releaseStepTimeout)
			_ = controller.Close(closeCtx)
			cancel()
		}
	}()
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
	targetModel, err := openCodeModel(profile)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the stored OpenCode model settings are invalid")
	}
	if !sameOpenCodeModel(session.Model, targetModel) {
		switchCtx, cancelSwitch := boundedContext(ctx, controllerStartupTimeout)
		session, err = controller.SwitchModel(switchCtx, binding.NativeLocator, *targetModel)
		cancelSwitch()
		if err != nil {
			var switchFailure *managedopencode.ModelSwitchError
			if errors.As(err, &switchFailure) && switchFailure.DefiniteNoEffect {
				return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "OpenCode rejected the binding's requested model settings")
			}
			return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode requested settings could not be restored exactly", store.Patch{ClearEffectiveSettings: true})
		}
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact OpenCode resume result could not be recorded")
	}
	attachCtx, cancelAttach := boundedContext(ctx, proxyHandshakeTimeout)
	attachment, err := controller.Attach(attachCtx, binding.NativeLocator)
	cancelAttach()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Teamup OpenCode reattachment outcome is unknown")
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
	manager.retainOpenCodeControl(done.ID, &managedOpenCodeControl{controller: controller})
	retained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) releaseOpenCode(ctx context.Context, request MutationRequest) service.Outcome {
	binding, journal, replay, err := manager.store.Reserve(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision,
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
	idleCtx, cancelIdle := boundedContext(ctx, releaseStepTimeout)
	err = control.controller.WaitIdle(idleCtx, binding.NativeLocator)
	cancelIdle()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "turn_active", "the OpenCode worker did not become idle before release")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "controller_stop_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the OpenCode controller stop boundary could not be recorded")
	}
	closeCtx, cancelClose := boundedContext(ctx, releaseStepTimeout)
	err = control.controller.Close(closeCtx)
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

func effectiveOpenCodeSettings(session managedopencode.Session, profile config.Profile) store.Settings {
	model, effort := profile.Model, profile.ReasoningEffort
	var effortPointer *string
	if effort != "" {
		effortPointer = &effort
	}
	if session.Model != nil {
		model = session.Model.ProviderID + "/" + session.Model.ID
		if session.Model.Variant != "" {
			effort = session.Model.Variant
			effortPointer = &effort
		} else {
			effortPointer = nil
		}
	}
	sandbox := profile.Sandbox
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	return store.Settings{Model: &model, ReasoningEffort: effortPointer, Sandbox: &sandbox, ObservedAt: &observed}
}

func requestedOpenCodeSettings(profile config.Profile) store.Settings {
	model, effort, sandbox := profile.Model, profile.ReasoningEffort, profile.Sandbox
	var effortPointer *string
	if effort != "" {
		effortPointer = &effort
	}
	return store.Settings{Model: &model, ReasoningEffort: effortPointer, Sandbox: &sandbox}
}

func sameOpenCodeModel(observed, requested *managedopencode.ModelRef) bool {
	return observed != nil && requested != nil && observed.ProviderID == requested.ProviderID && observed.ID == requested.ID && observed.Variant == requested.Variant
}

func decodeOpenCodeProfileSnapshot(raw json.RawMessage) (config.Profile, error) {
	var snapshot profileSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Profile.Adapter != config.OpenCodeAdapterID {
		return config.Profile{}, errors.New("invalid stored OpenCode profile snapshot")
	}
	return snapshot.Profile, nil
}

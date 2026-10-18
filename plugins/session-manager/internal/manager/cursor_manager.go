package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/cursoracp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (manager *NativeManager) spawnCursor(ctx context.Context, request SpawnRequest, profile config.Profile) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: CandidateACPDescriptor{AdapterID: config.CursorAdapterID, Label: "Cursor"}}
	profile, err := prepareRuntime(ctx, manager.cursorRuntime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("setup_required", "the Cursor and Teamup executables could not be resolved")
		})
	}
	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("internal_error", "the Cursor worker profile could not be recorded")
		})
	}
	binding, journal, replay, err := manager.createSpawn(ctx, store.SpawnRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: cursoracp.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: cursoracp.SubjectNamespace, ProfileSnapshot: snapshot,
		ServiceContext: manager.currentStoreServiceContext(),
	})
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return storeFailure(err) })
	}
	if replay {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.replayBinding(binding, journal, request.InputDigest, "worker.spawn", "")
		})
	}
	acquisition.bindingID = binding.ID

	bridge, err := manager.cursorRuntime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the private Cursor MCP bridge could not be initialized")
		})
	}
	controller, capabilities, err := manager.launchCursor(ctx, &acquisition, profile)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", err.Error())
		})
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "Cursor ACP did not advertise exact load and HTTP MCP support")
		})
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
		})
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Cursor creation boundary could not be recorded")
		})
	}
	createCtx, cancelCreate := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.NewSession(createCtx, profile.Workspace, []cursoracp.MCPServer{bridge.MCPServer()})
	cancelCreate()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCursorNativeError(ctx, request.CommandID, err) })
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	err = manager.store.SetNativeIdentity(persistCtx, request.CommandID, cursoracp.SubjectNamespace, session.ID)
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the created Cursor conversation could not be durably recorded")
		})
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
		})
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishOwnershipError(ctx, request.CommandID, err) })
	}
	if err = bridge.SetManagedContext(acquisition.context); err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishOwnershipError(ctx, request.CommandID, err) })
	}
	configured, err := manager.configureCursor(ctx, controller, bridge, profile, session)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCursorNativeError(ctx, request.CommandID, err) })
	}
	if err = bridge.Bind(session.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the Cursor bridge could not bind the created conversation")
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCursor(onboardCtx, controller, bridge, request.CommandID, "native_identity_recorded", session.ID, profile.BaseInstructions, true)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCursorOnboardingError(ctx, request.CommandID, err) })
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the Cursor native delivery pump could not be enabled")
		})
	}
	effective := effectiveCursorSettings(profile, configured)
	persistCtx, cancelPersist = persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCursorControl(done.ID, &managedCursorControl{controller: controller, bridge: bridge, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) enrollCursor(ctx context.Context, request EnrollRequest, profile config.Profile) (outcome service.Outcome) {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: CandidateACPDescriptor{AdapterID: config.CursorAdapterID, Label: "Cursor"}}
	profile.Model, profile.ReasoningEffort = "", ""
	profile, err := prepareRuntime(ctx, manager.cursorRuntime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("setup_required", "the Cursor and Teamup executables could not be resolved")
		})
	}
	if !acp.ValidSessionID(request.Input.NativeConversationID) {
		return failure("context_mismatch", "the exact Cursor conversation ID is invalid")
	}
	defer func() { outcome = acquisition.settleReservation(ctx, outcome) }()
	if err = acquisition.beginReservation(ctx, store.BindingReservationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.enroll", ProfileID: request.Input.ProfileID, AdapterID: cursoracp.AdapterID, SubjectNamespace: cursoracp.SubjectNamespace, NativeLocator: request.Input.NativeConversationID}); err != nil {
		return storeFailure(err)
	}
	controller, capabilities, err := manager.launchCursor(ctx, &acquisition, profile)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return failure("provider_unavailable", err.Error()) })
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("unsupported_configuration", "Cursor ACP did not advertise exact load and HTTP MCP support")
		})
	}
	if !acp.ValidSessionID(request.Input.NativeConversationID) {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("context_mismatch", "the exact Cursor conversation ID is invalid")
		})
	}
	session := cursoracp.SessionInfo{ID: request.Input.NativeConversationID}
	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("internal_error", "the adopted Cursor worker profile could not be recorded")
		})
	}
	requested := requestedCursorSettings(profile)
	binding, journal, replay, err := manager.createEnroll(ctx, store.EnrollRequest{
		ReservedBindingID: acquisition.reservation.reservation.BindingID, ReservationAttempt: acquisition.reservation.attempt,
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: cursoracp.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: cursoracp.SubjectNamespace,
		ProfileSnapshot:  snapshot, NativeLocator: session.ID, RequestedSettings: requested,
		ServiceContext: manager.currentStoreServiceContext(),
	})
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return storeFailure(err) })
	}
	if replay {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.replayBinding(binding, journal, request.InputDigest, "worker.enroll", "")
		})
	}
	acquisition.bindingID = binding.ID
	bridge, err := manager.cursorRuntime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "provider_unavailable", "the private Cursor MCP bridge could not be initialized")
		})
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
		})
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishOwnershipError(ctx, request.CommandID, err) })
	}
	if err = bridge.SetManagedContext(acquisition.context); err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishOwnershipError(ctx, request.CommandID, err) })
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "internal_error", "the Cursor resume boundary could not be recorded")
		})
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	loaded, err := controller.LoadSession(resumeCtx, profile.Workspace, session.ID, []cursoracp.MCPServer{bridge.MCPServer()})
	cancelResume()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCursorNativeError(ctx, request.CommandID, err) })
	}
	if loaded.ID != session.ID {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "Cursor returned a different native conversation after exact resume")
		})
	}
	configured := loaded
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact Cursor resume result could not be recorded")
		})
	}
	if err = bridge.Bind(session.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the Cursor bridge could not bind the selected conversation")
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCursor(onboardCtx, controller, bridge, request.CommandID, "resume_observed", session.ID, profile.BaseInstructions, true)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCursorOnboardingError(ctx, request.CommandID, err) })
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the Cursor native delivery pump could not be enabled")
		})
	}
	effective := effectiveCursorSettings(profile, configured)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCursorControl(done.ID, &managedCursorControl{controller: controller, bridge: bridge, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) acquireCursor(ctx context.Context, request MutationRequest) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: CandidateACPDescriptor{AdapterID: config.CursorAdapterID, Label: "Cursor"}}
	binding, journal, replay, err := manager.reserveMutation(ctx, request)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return storeFailure(err) })
	}
	if replay || journal.Terminal != "" {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
		})
	}
	acquisition.bindingID = binding.ID
	profile, err := decodeCursorProfileSnapshot(binding.ProfileSnapshot)
	if err != nil || binding.AdapterID != cursoracp.AdapterID || binding.SubjectNamespace != cursoracp.SubjectNamespace {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the stored Cursor worker profile is invalid")
		})
	}
	profile.Workspace = manager.config.Workspace
	profile.Model, profile.ReasoningEffort = "", ""
	profile, err = prepareRuntime(ctx, manager.cursorRuntime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", "the Cursor and Teamup executables are unavailable")
		})
	}
	bridge, err := manager.cursorRuntime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the private Cursor MCP bridge could not be initialized")
		})
	}
	controller, capabilities, err := manager.launchCursor(ctx, &acquisition, profile)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", err.Error())
		})
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "Cursor ACP did not advertise exact load and HTTP MCP support")
		})
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
		})
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishOwnershipError(ctx, request.CommandID, err) })
	}
	if err = bridge.SetManagedContext(acquisition.context); err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishOwnershipError(ctx, request.CommandID, err) })
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Cursor resume boundary could not be recorded")
		})
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.LoadSession(resumeCtx, profile.Workspace, binding.NativeLocator, []cursoracp.MCPServer{bridge.MCPServer()})
	cancelResume()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCursorNativeError(ctx, request.CommandID, err) })
	}
	if session.ID != binding.NativeLocator {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "Cursor resumed a different native conversation")
		})
	}
	// LoadSession returns current native defaults; exact resume has no settings effect.
	configured := session
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact Cursor resume result could not be recorded")
		})
	}
	if err = bridge.Bind(binding.NativeLocator, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the Cursor bridge could not bind the resumed conversation")
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCursor(onboardCtx, controller, bridge, request.CommandID, "resume_observed", binding.NativeLocator, profile.BaseInstructions, false)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCursorOnboardingError(ctx, request.CommandID, err) })
	}
	if member != binding.MemberID {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the pinned Cursor conversation recovered a different Teamup member")
		})
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the Cursor native delivery pump could not be enabled")
		})
	}
	effective := effectiveCursorSettings(profile, configured)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCursorControl(done.ID, &managedCursorControl{controller: controller, bridge: bridge, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) releaseCursor(ctx context.Context, request MutationRequest) service.Outcome {
	manager.mu.Lock()
	retained := manager.cursorControls[request.Input.BindingID]
	retryIdle := retained != nil && !channelClosed(retained.controller.Done()) && retained.controller.Idle()
	manager.mu.Unlock()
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
	control := manager.cursorControls[binding.ID]
	manager.mu.Unlock()
	if control == nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned Cursor controller handle is unavailable")
	}
	if !control.controller.Idle() {
		return manager.finishFailure(ctx, request.CommandID, "failed", "turn_active", "the Cursor worker has an active native turn")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "drain_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Cursor bridge drain boundary could not be recorded")
	}
	drainCtx, cancelDrain := boundedContext(ctx, releaseStepTimeout)
	err = control.bridge.Drain(drainCtx)
	cancelDrain()
	if err != nil {
		return manager.finishACPDrainFailure(ctx, request.CommandID, "Cursor", control.controller.Idle())
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_requested", "drain_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Cursor bridge drain result could not be recorded")
	}
	idleCtx, cancelIdle := boundedContext(ctx, releaseStepTimeout)
	err = control.controller.WaitIdle(idleCtx)
	cancelIdle()
	if err != nil {
		return manager.finishACPDrainFailure(ctx, request.CommandID, "Cursor", control.controller.Idle())
	}
	closeCtx, cancelClose := boundedContext(ctx, releaseStepTimeout)
	err = control.bridge.Close(closeCtx)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Cursor bridge shutdown could not be established")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_observed", "controller_stop_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Cursor controller stop boundary could not be recorded")
	}
	closeCtx, cancelClose = boundedContext(ctx, releaseStepTimeout)
	err = manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned Cursor controller shutdown could not be established")
	}
	manager.mu.Lock()
	delete(manager.cursorControls, binding.ID)
	manager.mu.Unlock()
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) launchCursor(ctx context.Context, acquisition *nativeAcquisition, profile config.Profile) (CursorController, cursoracp.Capabilities, error) {
	if err := acquisition.ensureAuthority(ctx); err != nil {
		return nil, cursoracp.Capabilities{}, err
	}
	if err := acquisition.beforeLaunch(ctx, false); err != nil {
		return nil, cursoracp.Capabilities{}, err
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.cursorRuntime.Launch(launchCtx, acquisition.authority, profile)
	acquisition.launchError = err
	cancelLaunch()
	if controller == nil {
		_ = acquisition.finishLaunchAttempt()
	}
	if controller != nil {
		captureErr := acquisition.captureProcess(controller)
		if captureErr == nil && acquisition.bindingID != "" {
			captureErr = acquisition.recordProcess(ctx, acquisition.bindingID, controller)
		}
		if captureErr != nil {
			return controller, cursoracp.Capabilities{}, captureErr
		}
	}
	if err != nil {
		return controller, cursoracp.Capabilities{}, errors.New("Cursor ACP could not be started")
	}
	initializeCtx, cancelInitialize := boundedContext(ctx, controllerStartupTimeout)
	capabilities, err := controller.Initialize(initializeCtx)
	cancelInitialize()
	if err != nil {
		return controller, cursoracp.Capabilities{}, errors.New("Cursor ACP initialization failed")
	}
	authenticateCtx, cancelAuthenticate := boundedContext(ctx, controllerStartupTimeout)
	err = controller.Authenticate(authenticateCtx)
	cancelAuthenticate()
	if err != nil {
		return controller, cursoracp.Capabilities{}, errors.New("Cursor ACP authentication failed")
	}
	return controller, capabilities, nil
}

func (manager *NativeManager) configureCursor(ctx context.Context, controller CursorController, bridge CopilotBridge, profile config.Profile, session cursoracp.Session) (cursoracp.Session, error) {
	if session.ID == "" {
		return cursoracp.Session{}, errors.New("Cursor returned an empty native conversation identity")
	}
	settingsCtx, cancelSettings := boundedContext(ctx, controllerStartupTimeout)
	defer cancelSettings()
	if err := controller.SetMode(settingsCtx, session.ID, "agent"); err != nil {
		return cursoracp.Session{}, err
	}
	if err := controller.SetModel(settingsCtx, session.ID, profile.Model); err != nil {
		return cursoracp.Session{}, cursorConfigurationUncertain(err)
	}
	if err := controller.SetConfigOption(settingsCtx, session.ID, "effort", profile.ReasoningEffort); err != nil {
		return cursoracp.Session{}, cursorConfigurationUncertain(err)
	}
	observed, err := controller.LoadSession(settingsCtx, profile.Workspace, session.ID, []cursoracp.MCPServer{bridge.MCPServer()})
	if err != nil {
		return cursoracp.Session{}, cursorConfigurationUncertain(err)
	}
	if observed.ID != session.ID || !cursorSettingsMatch(observed, profile.Model, profile.ReasoningEffort) {
		return cursoracp.Session{}, cursorConfigurationUncertain(errors.New("Cursor did not confirm the requested session settings"))
	}
	return observed, nil
}

func cursorConfigurationUncertain(cause error) error {
	return &cursoracp.ControllerError{
		Operation: "session/configure", Message: "the complete settings outcome was not confirmed",
		OutcomeUnknown: true, Cause: cause,
	}
}

func cursorSettingsMatch(session cursoracp.Session, model, effort string) bool {
	if session.Modes["currentModeId"] != "agent" || session.Models["currentModelId"] != model {
		return false
	}
	for _, option := range session.ConfigOptions {
		if option["id"] == "effort" && option["currentValue"] == effort {
			return true
		}
	}
	return false
}

func (manager *NativeManager) onboardCursor(ctx context.Context, controller CursorController, bridge CopilotBridge, commandID, phase, sessionID, baseInstructions string, recordMember bool) (string, error) {
	correlation := "teamup-cursor-onboarding:" + commandID
	if err := manager.store.RecordCorrelation(ctx, commandID, phase, "onboarding_requested", correlation); err != nil {
		return "", &onboardingError{err: err, code: "state_unknown", summary: "the Cursor onboarding correlation could not be recorded", outcomeUnknown: true}
	}
	text := "Call the status tool from the teamup MCP server exactly once. After it succeeds, review the room's current context and finish this onboarding turn with a brief READY response. Do not wait for future messages or begin project work in this turn."
	if baseInstructions != "" {
		text += " Project instructions: " + baseInstructions
	}
	type promptResult struct {
		value cursoracp.PromptResult
		err   error
	}
	prompt := make(chan promptResult, 1)
	go func() {
		value, promptErr := controller.Prompt(ctx, sessionID, text)
		prompt <- promptResult{value: value, err: promptErr}
	}()
	type evidenceResult struct {
		value copilotbridge.AttachEvidence
		err   error
	}
	evidence := make(chan evidenceResult, 1)
	go func() {
		value, evidenceErr := bridge.AwaitAttach(ctx)
		evidence <- evidenceResult{value: value, err: evidenceErr}
	}()
	attached, terminal, member := false, false, ""
	for !attached || !terminal {
		select {
		case result := <-evidence:
			if result.err != nil {
				return "", &onboardingError{err: result.err, code: "setup_required", summary: "the Cursor bridge did not prove attachment"}
			}
			if result.value.SessionID != sessionID || result.value.MemberID == "" {
				return "", &onboardingError{code: "context_mismatch", summary: "the Cursor bridge attached to a different native conversation"}
			}
			member = result.value.MemberID
			if recordMember {
				persistCtx, cancelPersist := persistenceContext(ctx)
				err := manager.store.RecordMemberEvidence(persistCtx, commandID, member)
				cancelPersist()
				if err != nil {
					return "", &onboardingError{err: err, code: "state_unknown", summary: "the Cursor connector identity evidence could not be recorded", outcomeUnknown: true}
				}
			}
			attached = true
		case result := <-prompt:
			if result.err != nil {
				return "", classifyCursorOnboardingError(result.err)
			}
			if result.value.SessionID != sessionID || result.value.StopReason == "" {
				return "", &onboardingError{code: "state_unknown", summary: "Cursor returned a mismatched onboarding result", outcomeUnknown: true}
			}
			terminal = true
		case <-controller.Faulted():
			return "", &onboardingError{code: "state_unknown", summary: "the Cursor ACP transport failed before onboarding completed; owned cleanup is required", outcomeUnknown: true}
		case <-controller.Done():
			return "", &onboardingError{code: "state_unknown", summary: "the Cursor ACP process exited before onboarding completed", outcomeUnknown: true}
		case <-ctx.Done():
			summary := fmt.Sprintf("the Cursor onboarding wait ended (native_terminal=%t, attachment_observed=%t): %v", terminal, attached, ctx.Err())
			return "", &onboardingError{err: ctx.Err(), code: "state_unknown", summary: summary, outcomeUnknown: true}
		}
	}
	if channelClosed(controller.Faulted()) || channelClosed(controller.Done()) {
		return "", &onboardingError{code: "state_unknown", summary: "the Cursor ACP controller became unavailable during onboarding", outcomeUnknown: true}
	}
	return member, nil
}

func classifyCursorOnboardingError(err error) *onboardingError {
	if native, ok := cursoracp.AsControllerError(err); ok && (native.OutcomeUnknown || !native.DefiniteNoEffect) {
		return &onboardingError{err: err, code: "state_unknown", summary: "the Cursor onboarding request outcome is unknown", outcomeUnknown: true}
	}
	return &onboardingError{err: err, code: "provider_unavailable", summary: "Cursor rejected the onboarding request before effect"}
}

func (manager *NativeManager) finishCursorOnboardingError(ctx context.Context, commandID string, err error) service.Outcome {
	var onboarding *onboardingError
	if !errors.As(err, &onboarding) {
		return manager.finishFailure(ctx, commandID, "outcome_unknown", "state_unknown", "the Cursor onboarding outcome is unknown")
	}
	terminal := "failed"
	if onboarding.outcomeUnknown {
		terminal = "outcome_unknown"
	}
	return manager.finishFailure(ctx, commandID, terminal, onboarding.code, onboarding.summary)
}

func (manager *NativeManager) finishCursorNativeError(ctx context.Context, commandID string, err error) service.Outcome {
	terminal, code, summary := "failed", "provider_unavailable", "Cursor rejected the native operation before effect"
	if native, ok := cursoracp.AsControllerError(err); ok && (native.OutcomeUnknown || !native.DefiniteNoEffect) {
		terminal, code, summary = "outcome_unknown", "state_unknown", "the Cursor native operation outcome is unknown"
	}
	return manager.finishFailure(ctx, commandID, terminal, code, summary)
}

func effectiveCursorSettings(profile config.Profile, observed cursoracp.Session) store.Settings {
	observedAt := time.Now().UTC().Format(time.RFC3339Nano)
	model, _ := observed.Models["currentModelId"].(string)
	var effort string
	for _, option := range observed.ConfigOptions {
		if option["id"] == "effort" {
			effort, _ = option["currentValue"].(string)
		}
	}
	sandbox := profile.Sandbox
	return store.Settings{Model: textPointer(model), ReasoningEffort: textPointer(effort), Sandbox: &sandbox, ObservedAt: &observedAt}
}

func requestedCursorSettings(profile config.Profile) store.Settings {
	model, effort, sandbox := profile.Model, profile.ReasoningEffort, profile.Sandbox
	return store.Settings{Model: textPointer(model), ReasoningEffort: textPointer(effort), Sandbox: &sandbox}
}

func decodeCursorProfileSnapshot(raw json.RawMessage) (config.Profile, error) {
	var snapshot profileSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Profile.Adapter != config.CursorAdapterID {
		return config.Profile{}, errors.New("invalid stored Cursor profile snapshot")
	}
	return snapshot.Profile, nil
}

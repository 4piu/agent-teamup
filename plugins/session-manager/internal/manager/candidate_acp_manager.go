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
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (manager *NativeManager) spawnCandidateACP(ctx context.Context, request SpawnRequest, profile config.Profile, runtime CandidateACPRuntime) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: runtime.Descriptor()}
	descriptor := runtime.Descriptor()
	profile, err := prepareRuntime(ctx, runtime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("setup_required", fmt.Sprintf("the %s and Teamup executables could not be resolved", descriptor.Label))
		})
	}
	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("internal_error", fmt.Sprintf("the %s worker profile could not be recorded", descriptor.Label))
		})
	}
	binding, journal, replay, err := manager.createSpawn(ctx, store.SpawnRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: descriptor.AdapterID, AdapterVersion: managedAdapterVersion, SubjectNamespace: descriptor.SubjectNamespace,
		ProfileSnapshot: snapshot, ServiceContext: manager.currentStoreServiceContext(),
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
	bridge, err := runtime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", fmt.Sprintf("the private %s MCP bridge could not be initialized", descriptor.Label))
		})
	}
	controller, capabilities, err := manager.launchCandidateACP(ctx, &acquisition, profile, runtime)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", err.Error())
		})
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", fmt.Sprintf("%s ACP did not advertise exact load and HTTP MCP support", descriptor.Label))
		})
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
		})
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", fmt.Sprintf("the %s creation boundary could not be recorded", descriptor.Label))
		})
	}
	createCtx, cancelCreate := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.NewSession(createCtx, profile.Workspace, []acp.MCPServer{bridge.MCPServer()})
	cancelCreate()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishCandidateACPNativeError(ctx, request.CommandID, descriptor, err)
		})
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	err = manager.store.SetNativeIdentity(persistCtx, request.CommandID, descriptor.SubjectNamespace, session.ID)
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the created %s conversation could not be durably recorded", descriptor.Label))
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
	settingsCtx, cancelSettings := boundedContext(ctx, controllerStartupTimeout)
	configured, err := runtime.Configure(settingsCtx, controller, bridge, profile, session)
	cancelSettings()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the %s session settings outcome could not be confirmed", descriptor.Label))
		})
	}
	if err = bridge.Bind(session.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", fmt.Sprintf("the %s bridge could not bind the created conversation", descriptor.Label))
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCandidateACP(onboardCtx, controller, bridge, descriptor, request.CommandID, "native_identity_recorded", session.ID, profile.BaseInstructions, true)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishCandidateACPOnboardingError(ctx, request.CommandID, descriptor, err)
		})
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", fmt.Sprintf("the %s native delivery pump could not be enabled", descriptor.Label))
		})
	}
	effective := effectiveCandidateACPSettings(profile, configured)
	persistCtx, cancelPersist = persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCandidateACPControl(done.ID, &managedCandidateACPControl{controller: controller, bridge: bridge, descriptor: descriptor, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) enrollCandidateACP(ctx context.Context, request EnrollRequest, profile config.Profile, runtime CandidateACPRuntime) (outcome service.Outcome) {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: runtime.Descriptor()}
	profile.Model, profile.ReasoningEffort = "", ""
	descriptor := runtime.Descriptor()
	profile, err := prepareRuntime(ctx, runtime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("setup_required", fmt.Sprintf("the %s and Teamup executables could not be resolved", descriptor.Label))
		})
	}
	if !acp.ValidSessionID(request.Input.NativeConversationID) {
		return failure("context_mismatch", "the exact ACP conversation ID is invalid")
	}
	defer func() { outcome = acquisition.settleReservation(ctx, outcome) }()
	if err = acquisition.beginReservation(ctx, store.BindingReservationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.enroll", ProfileID: request.Input.ProfileID, AdapterID: descriptor.AdapterID, SubjectNamespace: descriptor.SubjectNamespace, NativeLocator: request.Input.NativeConversationID}); err != nil {
		return storeFailure(err)
	}
	controller, capabilities, err := manager.launchCandidateACP(ctx, &acquisition, profile, runtime)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return failure("provider_unavailable", err.Error()) })
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("unsupported_configuration", fmt.Sprintf("%s ACP did not advertise exact load and HTTP MCP support", descriptor.Label))
		})
	}
	if !acp.ValidSessionID(request.Input.NativeConversationID) {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("context_mismatch", fmt.Sprintf("the exact %s conversation ID is invalid", descriptor.Label))
		})
	}
	session := acp.SessionInfo{ID: request.Input.NativeConversationID}
	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("internal_error", fmt.Sprintf("the adopted %s worker profile could not be recorded", descriptor.Label))
		})
	}
	requested := requestedCandidateACPSettings(profile)
	binding, journal, replay, err := manager.createEnroll(ctx, store.EnrollRequest{
		ReservedBindingID: acquisition.reservation.reservation.BindingID, ReservationAttempt: acquisition.reservation.attempt,
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: descriptor.AdapterID, AdapterVersion: managedAdapterVersion, SubjectNamespace: descriptor.SubjectNamespace,
		ProfileSnapshot: snapshot, NativeLocator: session.ID, RequestedSettings: requested, ServiceContext: manager.currentStoreServiceContext(),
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
	bridge, err := runtime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "provider_unavailable", fmt.Sprintf("the private %s MCP bridge could not be initialized", descriptor.Label))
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
			return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "internal_error", fmt.Sprintf("the %s resume boundary could not be recorded", descriptor.Label))
		})
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	loaded, err := controller.LoadSession(resumeCtx, profile.Workspace, session.ID, []acp.MCPServer{bridge.MCPServer()})
	cancelResume()
	if err != nil {
		if native, ok := acp.AsControllerError(err); ok && native.DefiniteNoEffect && !native.OutcomeUnknown {
			return cleanup.finish(ctx, func() service.Outcome {
				return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "provider_unavailable", fmt.Sprintf("%s rejected the exact conversation before resume", descriptor.Label))
			})
		}
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the %s exact resume outcome is unknown", descriptor.Label))
		})
	}
	if loaded.ID != session.ID {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("%s returned a different native conversation after exact resume", descriptor.Label))
		})
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the exact %s resume result could not be recorded", descriptor.Label))
		})
	}
	if err = bridge.Bind(session.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", fmt.Sprintf("the %s bridge could not bind the selected conversation", descriptor.Label))
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCandidateACP(onboardCtx, controller, bridge, descriptor, request.CommandID, "resume_observed", session.ID, profile.BaseInstructions, true)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishCandidateACPOnboardingError(ctx, request.CommandID, descriptor, err)
		})
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", fmt.Sprintf("the %s native delivery pump could not be enabled", descriptor.Label))
		})
	}
	effective := effectiveCandidateACPSettings(profile, loaded)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCandidateACPControl(done.ID, &managedCandidateACPControl{controller: controller, bridge: bridge, descriptor: descriptor, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) acquireCandidateACP(ctx context.Context, request MutationRequest, runtime CandidateACPRuntime) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: runtime.Descriptor()}
	descriptor := runtime.Descriptor()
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
	profile, err := decodeCandidateACPProfileSnapshot(binding.ProfileSnapshot, descriptor)
	if err != nil || binding.AdapterID != descriptor.AdapterID || binding.SubjectNamespace != descriptor.SubjectNamespace {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", fmt.Sprintf("the stored %s worker profile is invalid", descriptor.Label))
		})
	}
	profile.Workspace = manager.config.Workspace
	profile.Model, profile.ReasoningEffort = "", ""
	profile, err = prepareRuntime(ctx, runtime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", fmt.Sprintf("the %s and Teamup executables are unavailable", descriptor.Label))
		})
	}
	bridge, err := runtime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", fmt.Sprintf("the private %s MCP bridge could not be initialized", descriptor.Label))
		})
	}
	controller, capabilities, err := manager.launchCandidateACP(ctx, &acquisition, profile, runtime)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", err.Error())
		})
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", fmt.Sprintf("%s ACP did not advertise exact load and HTTP MCP support", descriptor.Label))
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
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", fmt.Sprintf("the %s resume boundary could not be recorded", descriptor.Label))
		})
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.LoadSession(resumeCtx, profile.Workspace, binding.NativeLocator, []acp.MCPServer{bridge.MCPServer()})
	cancelResume()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishCandidateACPNativeError(ctx, request.CommandID, descriptor, err)
		})
	}
	if session.ID != binding.NativeLocator {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", fmt.Sprintf("%s resumed a different native conversation", descriptor.Label))
		})
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the exact %s resume result could not be recorded", descriptor.Label))
		})
	}
	if err = bridge.Bind(binding.NativeLocator, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", fmt.Sprintf("the %s bridge could not bind the resumed conversation", descriptor.Label))
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCandidateACP(onboardCtx, controller, bridge, descriptor, request.CommandID, "resume_observed", binding.NativeLocator, profile.BaseInstructions, false)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishCandidateACPOnboardingError(ctx, request.CommandID, descriptor, err)
		})
	}
	if member != binding.MemberID {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", fmt.Sprintf("the pinned %s conversation recovered a different Teamup member", descriptor.Label))
		})
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", fmt.Sprintf("the %s native delivery pump could not be enabled", descriptor.Label))
		})
	}
	effective := effectiveCandidateACPSettings(profile, session)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCandidateACPControl(done.ID, &managedCandidateACPControl{controller: controller, bridge: bridge, descriptor: descriptor, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) releaseCandidateACP(ctx context.Context, request MutationRequest, runtime CandidateACPRuntime) service.Outcome {
	descriptor := runtime.Descriptor()
	manager.mu.Lock()
	retained := manager.candidateControls[request.Input.BindingID]
	retryIdle := retained != nil && retained.descriptor == descriptor && !channelClosed(retained.controller.Done()) && retained.controller.Idle()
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
	control := manager.candidateControls[binding.ID]
	manager.mu.Unlock()
	if control == nil || control.descriptor != descriptor {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the owned %s controller handle is unavailable", descriptor.Label))
	}
	if !control.controller.Idle() {
		return manager.finishFailure(ctx, request.CommandID, "failed", "turn_active", fmt.Sprintf("the %s worker has an active native turn", descriptor.Label))
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "drain_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", fmt.Sprintf("the %s bridge drain boundary could not be recorded", descriptor.Label))
	}
	drainCtx, cancelDrain := boundedContext(ctx, releaseStepTimeout)
	err = control.bridge.Drain(drainCtx)
	cancelDrain()
	if err != nil {
		return manager.finishACPDrainFailure(ctx, request.CommandID, descriptor.Label, control.controller.Idle())
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_requested", "drain_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the %s bridge drain result could not be recorded", descriptor.Label))
	}
	idleCtx, cancelIdle := boundedContext(ctx, releaseStepTimeout)
	err = control.controller.WaitIdle(idleCtx)
	cancelIdle()
	if err != nil {
		return manager.finishACPDrainFailure(ctx, request.CommandID, descriptor.Label, control.controller.Idle())
	}
	closeCtx, cancelClose := boundedContext(ctx, releaseStepTimeout)
	err = control.bridge.Close(closeCtx)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the %s bridge shutdown could not be established", descriptor.Label))
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_observed", "controller_stop_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the %s controller stop boundary could not be recorded", descriptor.Label))
	}
	closeCtx, cancelClose = boundedContext(ctx, releaseStepTimeout)
	err = manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the owned %s controller shutdown could not be established", descriptor.Label))
	}
	manager.mu.Lock()
	delete(manager.candidateControls, binding.ID)
	manager.mu.Unlock()
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) launchCandidateACP(ctx context.Context, acquisition *nativeAcquisition, profile config.Profile, runtime CandidateACPRuntime) (CopilotController, acp.Capabilities, error) {
	if err := acquisition.ensureAuthority(ctx); err != nil {
		return nil, acp.Capabilities{}, err
	}
	if err := acquisition.beforeLaunch(ctx, false); err != nil {
		return nil, acp.Capabilities{}, err
	}
	descriptor := runtime.Descriptor()
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := runtime.Launch(launchCtx, acquisition.authority, profile)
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
			return controller, acp.Capabilities{}, captureErr
		}
	}
	if err != nil {
		return controller, acp.Capabilities{}, fmt.Errorf("%s ACP could not be started", descriptor.Label)
	}
	initializeCtx, cancelInitialize := boundedContext(ctx, controllerStartupTimeout)
	capabilities, err := controller.Initialize(initializeCtx)
	cancelInitialize()
	if err != nil {
		return controller, acp.Capabilities{}, fmt.Errorf("%s ACP initialization failed", descriptor.Label)
	}
	authenticateCtx, cancelAuthenticate := boundedContext(ctx, controllerStartupTimeout)
	err = runtime.Authenticate(authenticateCtx, controller, capabilities, profile)
	cancelAuthenticate()
	if err != nil {
		return controller, acp.Capabilities{}, fmt.Errorf("%s ACP authentication failed", descriptor.Label)
	}
	return controller, capabilities, nil
}

func (manager *NativeManager) onboardCandidateACP(ctx context.Context, controller CopilotController, bridge CopilotBridge, descriptor CandidateACPDescriptor, commandID, phase, sessionID, baseInstructions string, recordMember bool) (string, error) {
	correlation := "teamup-" + descriptor.ConnectorName + "-onboarding:" + commandID
	if err := manager.store.RecordCorrelation(ctx, commandID, phase, "onboarding_requested", correlation); err != nil {
		return "", &onboardingError{err: err, code: "state_unknown", summary: fmt.Sprintf("the %s onboarding correlation could not be recorded", descriptor.Label), outcomeUnknown: true}
	}
	text := "Call the status tool from the teamup MCP server exactly once. After it succeeds, review the room's current context and finish this onboarding turn with a brief READY response. Do not wait for future messages or begin project work in this turn."
	if baseInstructions != "" {
		text += " Project instructions: " + baseInstructions
	}
	type promptResult struct {
		value acp.PromptResult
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
				return "", &onboardingError{err: result.err, code: "setup_required", summary: fmt.Sprintf("the %s bridge did not prove attachment", descriptor.Label)}
			}
			if result.value.SessionID != sessionID || result.value.MemberID == "" {
				return "", &onboardingError{code: "context_mismatch", summary: fmt.Sprintf("the %s bridge attached to a different native conversation", descriptor.Label)}
			}
			member = result.value.MemberID
			if recordMember {
				persistCtx, cancelPersist := persistenceContext(ctx)
				err := manager.store.RecordMemberEvidence(persistCtx, commandID, member)
				cancelPersist()
				if err != nil {
					return "", &onboardingError{err: err, code: "state_unknown", summary: fmt.Sprintf("the %s connector identity evidence could not be recorded", descriptor.Label), outcomeUnknown: true}
				}
			}
			attached = true
		case result := <-prompt:
			if result.err != nil {
				return "", classifyCandidateACPOnboardingError(result.err, descriptor)
			}
			if result.value.SessionID != sessionID || result.value.StopReason == "" {
				return "", &onboardingError{code: "state_unknown", summary: fmt.Sprintf("%s returned a mismatched onboarding result", descriptor.Label), outcomeUnknown: true}
			}
			terminal = true
		case <-controller.Faulted():
			return "", &onboardingError{code: "state_unknown", summary: fmt.Sprintf("the %s ACP transport failed before onboarding completed; owned cleanup is required", descriptor.Label), outcomeUnknown: true}
		case <-controller.Done():
			return "", &onboardingError{code: "state_unknown", summary: fmt.Sprintf("the %s ACP process exited before onboarding completed", descriptor.Label), outcomeUnknown: true}
		case <-ctx.Done():
			summary := fmt.Sprintf("the %s onboarding wait ended (native_terminal=%t, attachment_observed=%t): %v", descriptor.Label, terminal, attached, ctx.Err())
			return "", &onboardingError{err: ctx.Err(), code: "state_unknown", summary: summary, outcomeUnknown: true}
		}
	}
	if channelClosed(controller.Faulted()) || channelClosed(controller.Done()) {
		return "", &onboardingError{code: "state_unknown", summary: fmt.Sprintf("the %s ACP controller became unavailable during onboarding", descriptor.Label), outcomeUnknown: true}
	}
	return member, nil
}

func classifyCandidateACPOnboardingError(err error, descriptor CandidateACPDescriptor) *onboardingError {
	if native, ok := acp.AsControllerError(err); ok && (native.OutcomeUnknown || !native.DefiniteNoEffect) {
		return &onboardingError{err: err, code: "state_unknown", summary: fmt.Sprintf("the %s onboarding request outcome is unknown", descriptor.Label), outcomeUnknown: true}
	}
	return &onboardingError{err: err, code: "provider_unavailable", summary: fmt.Sprintf("%s rejected the onboarding request before effect", descriptor.Label)}
}

func (manager *NativeManager) finishCandidateACPOnboardingError(ctx context.Context, commandID string, descriptor CandidateACPDescriptor, err error) service.Outcome {
	var onboarding *onboardingError
	if !errors.As(err, &onboarding) {
		return manager.finishFailure(ctx, commandID, "outcome_unknown", "state_unknown", fmt.Sprintf("the %s onboarding outcome is unknown", descriptor.Label))
	}
	terminal := "failed"
	if onboarding.outcomeUnknown {
		terminal = "outcome_unknown"
	}
	return manager.finishFailure(ctx, commandID, terminal, onboarding.code, onboarding.summary)
}

func (manager *NativeManager) finishCandidateACPNativeError(ctx context.Context, commandID string, descriptor CandidateACPDescriptor, err error) service.Outcome {
	terminal, code := "failed", "provider_unavailable"
	summary := fmt.Sprintf("%s rejected the native operation before effect", descriptor.Label)
	if native, ok := acp.AsControllerError(err); ok && (native.OutcomeUnknown || !native.DefiniteNoEffect) {
		terminal, code = "outcome_unknown", "state_unknown"
		summary = fmt.Sprintf("the %s native operation outcome is unknown", descriptor.Label)
	}
	return manager.finishFailure(ctx, commandID, terminal, code, summary)
}

func effectiveCandidateACPSettings(profile config.Profile, session acp.Session) store.Settings {
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	var model, effort string
	effortID := "reasoning_effort"
	if profile.Adapter == config.KimiAdapterID {
		effortID = "thinking"
	}
	// These are the same harness-specific native fields verified by Configure.
	// A load response without them remains unknown, never copied from intent.
	for _, option := range session.ConfigOptions {
		switch option["id"] {
		case "model":
			model = candidateConfigValue(option["currentValue"])
		case effortID:
			effort = candidateConfigValue(option["currentValue"])
		}
	}
	sandbox := profile.Sandbox
	return store.Settings{Model: textPointer(model), ReasoningEffort: textPointer(effort), Sandbox: &sandbox, ObservedAt: &observed}
}

func requestedCandidateACPSettings(profile config.Profile) store.Settings {
	model, effort, sandbox := profile.Model, profile.ReasoningEffort, profile.Sandbox
	return store.Settings{Model: textPointer(model), ReasoningEffort: textPointer(effort), Sandbox: &sandbox}
}

func decodeCandidateACPProfileSnapshot(raw json.RawMessage, descriptor CandidateACPDescriptor) (config.Profile, error) {
	var snapshot profileSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Profile.Adapter != descriptor.AdapterID {
		return config.Profile{}, fmt.Errorf("invalid stored %s profile snapshot", descriptor.Label)
	}
	return snapshot.Profile, nil
}

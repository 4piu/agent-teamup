package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (manager *NativeManager) enrollCopilot(ctx context.Context, request EnrollRequest, profile config.Profile) (outcome service.Outcome) {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: CandidateACPDescriptor{AdapterID: config.CopilotAdapterID, Label: "Copilot"}}
	profile.Model, profile.ReasoningEffort = "", ""
	profile, err := prepareRuntime(ctx, manager.copilotRuntime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("setup_required", copilotFailureSummary("prepare Copilot worker", err))
		})
	}
	if !acp.ValidSessionID(request.Input.NativeConversationID) {
		return failure("context_mismatch", "the exact Copilot conversation ID is invalid")
	}
	defer func() { outcome = acquisition.settleReservation(ctx, outcome) }()
	if err = acquisition.beginReservation(ctx, store.BindingReservationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.enroll", ProfileID: request.Input.ProfileID, AdapterID: acp.AdapterID, SubjectNamespace: acp.SubjectNamespace, NativeLocator: request.Input.NativeConversationID}); err != nil {
		return storeFailure(err)
	}
	controller, capabilities, err := manager.launchCopilot(ctx, &acquisition, profile)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("provider_unavailable", copilotFailureSummary("launch Copilot worker", err))
		})
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("unsupported_configuration", "Copilot ACP did not advertise exact load and HTTP MCP support")
		})
	}
	if !acp.ValidSessionID(request.Input.NativeConversationID) {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("context_mismatch", "the exact Copilot conversation ID is invalid")
		})
	}
	session := acp.SessionInfo{ID: request.Input.NativeConversationID}
	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("internal_error", "the adopted Copilot worker profile could not be recorded")
		})
	}
	requested := requestedCopilotSettings(profile)
	binding, journal, replay, err := manager.createEnroll(ctx, store.EnrollRequest{
		ReservedBindingID: acquisition.reservation.reservation.BindingID, ReservationAttempt: acquisition.reservation.attempt,
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: acp.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: acp.SubjectNamespace,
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

	bridge, err := manager.copilotRuntime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "provider_unavailable", "the private Copilot MCP bridge could not be initialized")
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
	manager.recordBridgeTurns(bridge, binding.ID)
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "internal_error", "the Copilot resume boundary could not be recorded")
		})
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	loaded, err := controller.LoadSession(resumeCtx, profile.Workspace, session.ID, []acp.MCPServer{bridge.MCPServer()})
	cancelResume()
	if err != nil {
		if native, ok := acp.AsControllerError(err); ok && native.DefiniteNoEffect && !native.OutcomeUnknown {
			return cleanup.finish(ctx, func() service.Outcome {
				return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "provider_unavailable", "Copilot rejected the exact conversation before resume")
			})
		}
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Copilot exact resume outcome is unknown")
		})
	}
	if loaded.ID != session.ID {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "Copilot returned a different native conversation after exact resume")
		})
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact Copilot resume result could not be recorded")
		})
	}
	if err = bridge.Bind(session.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the Copilot bridge could not bind the selected conversation")
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCopilot(onboardCtx, controller, bridge, request.CommandID, "resume_observed", session.ID, profile.BaseInstructions, true)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCopilotOnboardingError(ctx, request.CommandID, err) })
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the Copilot native delivery pump could not be enabled")
		})
	}
	effective := effectiveCopilotSettings(profile)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCopilotControl(done.ID, &managedCopilotControl{controller: controller, bridge: bridge, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) spawnCopilot(ctx context.Context, request SpawnRequest, profile config.Profile) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: CandidateACPDescriptor{AdapterID: config.CopilotAdapterID, Label: "Copilot"}}
	profile, err := prepareRuntime(ctx, manager.copilotRuntime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("setup_required", copilotFailureSummary("prepare Copilot worker", err))
		})
	}
	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return failure("internal_error", "the Copilot worker profile could not be recorded")
		})
	}
	binding, journal, replay, err := manager.createSpawn(ctx, store.SpawnRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: acp.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: acp.SubjectNamespace, ProfileSnapshot: snapshot,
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

	bridge, err := manager.copilotRuntime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the private Copilot MCP bridge could not be initialized")
		})
	}
	controller, capabilities, err := manager.launchCopilot(ctx, &acquisition, profile)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", copilotFailureSummary("launch Copilot worker", err))
		})
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "Copilot ACP did not advertise exact load and HTTP MCP support")
		})
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
		})
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Copilot creation boundary could not be recorded")
		})
	}
	createCtx, cancelCreate := boundedContext(ctx, controllerStartupTimeout)
	session, err := controller.NewSession(createCtx, profile.Workspace, []acp.MCPServer{bridge.MCPServer()})
	cancelCreate()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCopilotNativeError(ctx, request.CommandID, err) })
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	err = manager.store.SetNativeIdentity(persistCtx, request.CommandID, acp.SubjectNamespace, session.ID)
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the created Copilot conversation could not be durably recorded")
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
	manager.recordBridgeTurns(bridge, binding.ID)
	if err = bridge.Bind(session.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the Copilot bridge could not bind the created conversation")
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCopilot(onboardCtx, controller, bridge, request.CommandID, "native_identity_recorded", session.ID, profile.BaseInstructions, true)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCopilotOnboardingError(ctx, request.CommandID, err) })
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the Copilot native delivery pump could not be enabled")
		})
	}
	effective := effectiveCopilotSettings(profile)
	persistCtx, cancelPersist = persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCopilotControl(done.ID, &managedCopilotControl{controller: controller, bridge: bridge, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) acquireCopilot(ctx context.Context, request MutationRequest) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	cleanup := acpStartupCleanup{acquisition: &acquisition, descriptor: CandidateACPDescriptor{AdapterID: config.CopilotAdapterID, Label: "Copilot"}}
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
	fresh := binding.NativeLocator == ""
	profile, err := decodeCopilotProfileSnapshot(binding.ProfileSnapshot)
	if err != nil || binding.AdapterID != acp.AdapterID || binding.SubjectNamespace != acp.SubjectNamespace {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the stored Copilot worker profile is invalid")
		})
	}
	profile.Workspace = manager.config.Workspace
	if fresh {
		profile = clearedProfile(profile, binding)
	} else {
		profile.Model, profile.ReasoningEffort = "", ""
	}
	profile, err = prepareRuntime(ctx, manager.copilotRuntime, profile)
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", copilotFailureSummary("prepare Copilot worker", err))
		})
	}
	bridge, err := manager.copilotRuntime.OpenBridge(context.Background(), profile)
	cleanup.bridge = bridge
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the private Copilot MCP bridge could not be initialized")
		})
	}
	controller, capabilities, err := manager.launchCopilot(ctx, &acquisition, profile)
	cleanup.controller = controller
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", copilotFailureSummary("launch Copilot worker", err))
		})
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "Copilot ACP did not advertise exact load and HTTP MCP support")
		})
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
		})
	}
	if fresh {
		createCtx, cancelCreate := boundedContext(ctx, controllerStartupTimeout)
		session, createErr := controller.NewSession(createCtx, profile.Workspace, []acp.MCPServer{bridge.MCPServer()})
		cancelCreate()
		if createErr != nil {
			return cleanup.finish(ctx, func() service.Outcome { return manager.finishCopilotNativeError(ctx, request.CommandID, createErr) })
		}
		binding.NativeLocator = session.ID
		if err := manager.recordFreshIdentity(ctx, request.CommandID, binding.SubjectNamespace, binding.NativeLocator); err != nil {
			return cleanup.finish(ctx, func() service.Outcome {
				return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", err.Error())
			})
		}
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishOwnershipError(ctx, request.CommandID, err) })
	}
	if err = bridge.SetManagedContext(acquisition.context); err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishOwnershipError(ctx, request.CommandID, err) })
	}
	manager.recordBridgeTurns(bridge, binding.ID)
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Copilot resume boundary could not be recorded")
		})
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	session := acp.Session{ID: binding.NativeLocator}
	if !fresh {
		session, err = controller.LoadSession(resumeCtx, profile.Workspace, binding.NativeLocator, []acp.MCPServer{bridge.MCPServer()})
	}
	cancelResume()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCopilotNativeError(ctx, request.CommandID, err) })
	}
	if session.ID != binding.NativeLocator {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "Copilot resumed a different native conversation")
		})
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact Copilot resume result could not be recorded")
		})
	}
	if err = bridge.Bind(binding.NativeLocator, controller); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the Copilot bridge could not bind the resumed conversation")
		})
	}
	onboardCtx, cancelOnboard := context.WithCancel(ctx)
	member, err := manager.onboardCopilot(onboardCtx, controller, bridge, request.CommandID, "resume_observed", binding.NativeLocator, profile.BaseInstructions, false)
	cancelOnboard()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return manager.finishCopilotOnboardingError(ctx, request.CommandID, err) })
	}
	if member != binding.MemberID {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the pinned Copilot conversation recovered a different Teamup member")
		})
	}
	if err = bridge.EnableDeliveries(); err != nil {
		return cleanup.finish(ctx, func() service.Outcome {
			return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the Copilot native delivery pump could not be enabled")
		})
	}
	effective := effectiveCopilotSettings(profile)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return cleanup.finish(ctx, func() service.Outcome { return terminalPersistenceFailure(err) })
	}
	manager.retainCopilotControl(done.ID, &managedCopilotControl{controller: controller, bridge: bridge, owner: acquisition.owner, exit: &acquisition.exit})
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) releaseCopilot(ctx context.Context, request MutationRequest) service.Outcome {
	manager.mu.Lock()
	retained := manager.copilotControls[request.Input.BindingID]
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
	control := manager.copilotControls[binding.ID]
	manager.mu.Unlock()
	if control == nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned Copilot controller handle is unavailable")
	}
	if !control.controller.Idle() {
		return manager.finishFailure(ctx, request.CommandID, "failed", "turn_active", "the Copilot worker has an active native turn")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "drain_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Copilot bridge drain boundary could not be recorded")
	}
	drainCtx, cancelDrain := boundedContext(ctx, releaseStepTimeout)
	err = control.bridge.Drain(drainCtx)
	cancelDrain()
	if err != nil {
		return manager.finishACPDrainFailure(ctx, request.CommandID, "Copilot", control.controller.Idle())
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_requested", "drain_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Copilot bridge drain result could not be recorded")
	}
	idleCtx, cancelIdle := boundedContext(ctx, releaseStepTimeout)
	err = control.controller.WaitIdle(idleCtx)
	cancelIdle()
	if err != nil {
		return manager.finishACPDrainFailure(ctx, request.CommandID, "Copilot", control.controller.Idle())
	}
	closeCtx, cancelClose := boundedContext(ctx, releaseStepTimeout)
	err = control.bridge.Close(closeCtx)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Copilot bridge shutdown could not be established")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_observed", "controller_stop_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Copilot controller stop boundary could not be recorded")
	}
	closeCtx, cancelClose = boundedContext(ctx, releaseStepTimeout)
	err = manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned Copilot controller shutdown could not be established")
	}
	manager.mu.Lock()
	delete(manager.copilotControls, binding.ID)
	manager.mu.Unlock()
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) finishACPDrainFailure(ctx context.Context, commandID, label string, idle bool) service.Outcome {
	turn := "working"
	if idle {
		turn = "idle"
	}
	return manager.finishFailurePatch(ctx, commandID, "failed", "delivery_drain_incomplete", label+" delivery drain or idle release did not complete; the native controller is retained, input may remain fenced, and an explicit release retry can finish cleanup.", store.Patch{TurnState: &turn})
}

func (manager *NativeManager) launchCopilot(ctx context.Context, acquisition *nativeAcquisition, profile config.Profile) (CopilotController, acp.Capabilities, error) {
	if err := acquisition.ensureAuthority(ctx); err != nil {
		return nil, acp.Capabilities{}, err
	}
	if err := acquisition.beforeLaunch(ctx, false); err != nil {
		return nil, acp.Capabilities{}, err
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.copilotRuntime.Launch(launchCtx, acquisition.authority, profile)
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
		return controller, acp.Capabilities{}, fmt.Errorf("start Copilot ACP: %w", err)
	}
	initializeCtx, cancelInitialize := boundedContext(ctx, controllerStartupTimeout)
	capabilities, err := controller.Initialize(initializeCtx)
	cancelInitialize()
	if err != nil {
		return controller, acp.Capabilities{}, fmt.Errorf("initialize Copilot ACP: %w", err)
	}
	return controller, capabilities, nil
}

func copilotFailureSummary(step string, err error) string {
	// Match cleanup summaries' rune budget to fit the terminal API's
	// 1024-byte UTF-8 text limit even when a native diagnostic is oversized.
	cause := []rune(strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(err.Error(), "?"), "\x00", "?")))
	if len(cause) > 180 {
		cause = append(cause[:180], '…')
	}
	return step + ": " + string(cause)
}

func (manager *NativeManager) onboardCopilot(ctx context.Context, controller CopilotController, bridge CopilotBridge, commandID, phase, sessionID, baseInstructions string, recordMember bool) (string, error) {
	correlation := "teamup-copilot-onboarding:" + commandID
	if err := manager.store.RecordCorrelation(ctx, commandID, phase, "onboarding_requested", correlation); err != nil {
		return "", &onboardingError{err: err, code: "state_unknown", summary: "the Copilot onboarding correlation could not be recorded", outcomeUnknown: true}
	}
	// The prompt's first line carries the onboarding correlation, so the turn
	// can be found again in Copilot's own history, which keeps the text.
	text := copilotOnboardingMarker(correlation) + "\nCall the status tool from the teamup MCP server exactly once. After it succeeds, review the room's current context and finish this onboarding turn with a brief READY response. Do not wait for future messages or begin project work in this turn. " + askUserInstruction
	if baseInstructions != "" {
		text += " Project instructions: " + baseInstructions
	}
	type promptResult struct {
		value acp.PromptResult
		err   error
	}
	prompt := make(chan promptResult, 1)
	record := manager.beginOnboardingRecord(ctx, commandID, sessionID, correlation, text)
	go func() {
		// ACP runs one prompt at a time: the prompt in flight is the active turn.
		record.started(ctx)
		value, promptErr := controller.Prompt(ctx, sessionID, text)
		record.finishCopilot(value, promptErr)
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
				return "", &onboardingError{err: result.err, code: "setup_required", summary: "the Copilot bridge did not prove attachment"}
			}
			if result.value.SessionID != sessionID || result.value.MemberID == "" {
				return "", &onboardingError{code: "context_mismatch", summary: "the Copilot bridge attached to a different native conversation"}
			}
			member = result.value.MemberID
			if recordMember {
				persistCtx, cancelPersist := persistenceContext(ctx)
				err := manager.store.RecordMemberEvidence(persistCtx, commandID, member)
				cancelPersist()
				if err != nil {
					return "", &onboardingError{err: err, code: "state_unknown", summary: "the Copilot connector identity evidence could not be recorded", outcomeUnknown: true}
				}
			}
			attached = true
		case result := <-prompt:
			if result.err != nil {
				return "", classifyCopilotOnboardingError(result.err)
			}
			if result.value.SessionID != sessionID || result.value.StopReason == "" {
				return "", &onboardingError{code: "state_unknown", summary: "Copilot returned a mismatched onboarding result", outcomeUnknown: true}
			}
			terminal = true
		case <-controller.Faulted():
			return "", &onboardingError{code: "state_unknown", summary: "the Copilot ACP transport failed before onboarding completed; owned cleanup is required", outcomeUnknown: true}
		case <-controller.Done():
			return "", &onboardingError{code: "state_unknown", summary: "the Copilot ACP process exited before onboarding completed", outcomeUnknown: true}
		case <-ctx.Done():
			summary := fmt.Sprintf("the Copilot onboarding wait ended (native_terminal=%t, attachment_observed=%t): %v", terminal, attached, ctx.Err())
			return "", &onboardingError{err: ctx.Err(), code: "state_unknown", summary: summary, outcomeUnknown: true}
		}
	}
	if channelClosed(controller.Faulted()) || channelClosed(controller.Done()) {
		return "", &onboardingError{code: "state_unknown", summary: "the Copilot ACP controller became unavailable during onboarding", outcomeUnknown: true}
	}
	return member, nil
}

func classifyCopilotOnboardingError(err error) *onboardingError {
	if native, ok := acp.AsControllerError(err); ok && (native.OutcomeUnknown || !native.DefiniteNoEffect) {
		return &onboardingError{err: err, code: "state_unknown", summary: "the Copilot onboarding request outcome is unknown", outcomeUnknown: true}
	}
	return &onboardingError{err: err, code: "provider_unavailable", summary: "Copilot rejected the onboarding request before effect"}
}

func (manager *NativeManager) finishCopilotOnboardingError(ctx context.Context, commandID string, err error) service.Outcome {
	var onboarding *onboardingError
	if !errors.As(err, &onboarding) {
		return manager.finishFailure(ctx, commandID, "outcome_unknown", "state_unknown", "the Copilot onboarding outcome is unknown")
	}
	terminal := "failed"
	if onboarding.outcomeUnknown {
		terminal = "outcome_unknown"
	}
	return manager.finishFailure(ctx, commandID, terminal, onboarding.code, onboarding.summary)
}

func (manager *NativeManager) finishCopilotNativeError(ctx context.Context, commandID string, err error) service.Outcome {
	terminal, code, summary := "failed", "provider_unavailable", "Copilot rejected the native operation before effect"
	if native, ok := acp.AsControllerError(err); ok && (native.OutcomeUnknown || !native.DefiniteNoEffect) {
		terminal, code, summary = "outcome_unknown", "state_unknown", "the Copilot native operation outcome is unknown"
	}
	return manager.finishFailure(ctx, commandID, terminal, code, summary)
}

func effectiveCopilotSettings(profile config.Profile) store.Settings {
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	sandbox := profile.Sandbox
	return store.Settings{Model: textPointer(profile.Model), ReasoningEffort: textPointer(profile.ReasoningEffort), Sandbox: &sandbox, ObservedAt: &observed}
}

func requestedCopilotSettings(profile config.Profile) store.Settings {
	sandbox := profile.Sandbox
	return store.Settings{Model: textPointer(profile.Model), ReasoningEffort: textPointer(profile.ReasoningEffort), Sandbox: &sandbox}
}

func decodeCopilotProfileSnapshot(raw json.RawMessage) (config.Profile, error) {
	var snapshot profileSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Profile.Adapter != config.CopilotAdapterID {
		return config.Profile{}, errors.New("invalid stored Copilot profile snapshot")
	}
	return snapshot.Profile, nil
}

// copilotOnboardingMarker is the first line of the onboarding prompt: the
// correlation the turn record is keyed by.
func copilotOnboardingMarker(correlation string) string {
	return "[Teamup onboarding " + correlation + "]"
}

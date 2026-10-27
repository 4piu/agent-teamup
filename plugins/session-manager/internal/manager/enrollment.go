package manager

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// Enroll adopts one exact existing native conversation. Native read and every
// validation before CreateEnroll are read-only; after the reservation, the
// normal exact-resume/onboarding evidence boundary applies.
func (manager *NativeManager) enroll(ctx context.Context, request EnrollRequest) service.Outcome {
	defer manager.singleCommand(request.CommandID)()
	defer manager.holdMemberDetails(request.CommandID, request.Input.MemberDetails)()
	if manager.owners == nil {
		return failure("setup_required", "the native ownership service client is unavailable")
	}
	if journal, found, err := manager.store.Journal(ctx, request.CommandID); err != nil {
		return failure("internal_error", "the operation journal could not be read")
	} else if found {
		return manager.replay(ctx, journal, request.InputDigest, "worker.enroll", "")
	}

	if err := manager.awaitConfig(ctx, request.CreationSequence); err != nil {
		return failure("setup_required", err.Error())
	}
	profile, selected, err := manager.selectedEnroll(request.Input)
	if err != nil {
		return failure("unsupported_configuration", err.Error())
	}
	request.Input = selected
	switch profile.Adapter {
	case config.CodexAdapterID:
		return manager.enrollCodex(ctx, request, profile)
	case config.CopilotAdapterID:
		return manager.enrollCopilot(ctx, request, profile)
	case config.CursorAdapterID:
		if manager.cursorRuntime == nil {
			return failure("setup_required", "the requested adapter is recognized but not enabled by this manager")
		}
		return manager.enrollCursor(ctx, request, profile)
	case config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID:
		candidate := manager.candidateRuntimes[profile.Adapter]
		if candidate == nil {
			return failure("setup_required", "the requested adapter is recognized but not enabled by this manager")
		}
		return manager.enrollCandidateACP(ctx, request, profile, candidate)
	case config.OpenCodeAdapterID:
		if manager.openCodeRuntime == nil {
			return failure("setup_required", "the requested adapter is recognized but not enabled by this manager")
		}
		return manager.enrollOpenCode(ctx, request, profile)
	default:
		return failure("unsupported_operation", "worker enrollment is not supported by the requested adapter")
	}
}

func (manager *NativeManager) enrollCodex(ctx context.Context, request EnrollRequest, profile config.Profile) (outcome service.Outcome) {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	if !codex.ValidThreadID(request.Input.NativeConversationID) {
		return failure("context_mismatch", "the exact Codex conversation ID is invalid")
	}
	profile, err := prepareRuntime(ctx, manager.runtime, profile)
	if err != nil {
		return failure("setup_required", "the worker executables could not be resolved")
	}
	defer func() { outcome = acquisition.settleReservation(ctx, outcome) }()
	if err = acquisition.beginReservation(ctx, store.BindingReservationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.enroll", ProfileID: request.Input.ProfileID, AdapterID: codex.AdapterID, SubjectNamespace: codex.SubjectNamespace, NativeLocator: request.Input.NativeConversationID}); err != nil {
		return storeFailure(err)
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.runtime.Launch(launchCtx, acquisition.authority, profile)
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
		return failure("provider_unavailable", "Codex App Server could not be started")
	}

	resolveCtx, cancelResolve := boundedContext(ctx, controllerStartupTimeout)
	thread, err := controller.Read(resolveCtx, request.Input.NativeConversationID, true)
	cancelResolve()
	if err != nil {
		return classifyEnrollmentResolution(err)
	}
	if request.Input.Model != nil && (thread.Model == nil || *request.Input.Model != *thread.Model) ||
		request.Input.ReasoningEffort != nil && (thread.ReasoningEffort == nil || *request.Input.ReasoningEffort != *thread.ReasoningEffort) {
		return failure("unsupported_configuration", "the requested settings differ from the exact native conversation")
	}
	profile.Model, profile.ReasoningEffort = "", ""
	if thread.Model != nil {
		profile.Model = *thread.Model
	}
	if thread.ReasoningEffort != nil {
		profile.ReasoningEffort = *thread.ReasoningEffort
	}

	preflightCtx, cancelPreflight := boundedContext(ctx, controllerStartupTimeout)
	preflight, err := controller.Preflight(preflightCtx, codex.PreflightOptions{CWD: profile.Workspace})
	cancelPreflight()
	if err != nil {
		return preEffectOutcome(err)
	}
	snapshot, err := encodeCodexProfileSnapshot(profile, preflight.AccountContext, manager.codexNativeStore())
	if err != nil {
		return failure("internal_error", "the adopted worker profile could not be recorded")
	}
	requested := requestedSettings(profile, preflight.AccountContext)
	binding, journal, replay, err := manager.createEnroll(ctx, store.EnrollRequest{
		ReservedBindingID: acquisition.reservation.reservation.BindingID, ReservationAttempt: acquisition.reservation.attempt,
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: codex.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: codex.SubjectNamespace,
		ProfileSnapshot:  snapshot, NativeLocator: thread.ID, RequestedSettings: requested,
		ServiceContext: manager.currentStoreServiceContext(),
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, "worker.enroll", "")
	}

	plane, err := manager.runtime.OpenControl(binding.ID)
	if err != nil {
		return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "provider_unavailable", "private connector control could not be initialized")
	}
	planeRetained := false
	defer func() {
		if !planeRetained {
			_ = plane.Close()
		}
	}()
	lifecycle := plane.Lifecycle()
	proxyConfig, err := manager.runtime.ProxyConfig(profile, binding.ID, lifecycle.Path(), plane.DriverPath())
	if err != nil {
		return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "setup_required", "the managed connector could not be configured")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if err = plane.SetManagedContext(acquisition.context); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, "internal_error", "the native resume boundary could not be recorded")
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	observation, err := controller.Resume(resumeCtx, resumeOptions(profile, thread.ID, proxyConfig))
	cancelResume()
	if err != nil {
		terminal, code, summary := classifyNativeEffect(err)
		if terminal == "failed" {
			return manager.finishEnrollmentPreEffectFailure(ctx, request.CommandID, code, summary)
		}
		return manager.finishFailure(ctx, request.CommandID, terminal, code, summary)
	}
	if observation.Thread.ID != thread.ID {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "Codex returned a different native conversation after exact resume")
	}
	if err = plane.Bind(controller, thread.ID); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the native delivery controller could not be bound to the selected conversation")
	}
	connectCtx, cancelConnect := boundedContext(ctx, proxyHandshakeTimeout)
	err = lifecycle.WaitConnected(connectCtx)
	cancelConnect()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the managed connector lifecycle could not be established")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact resume result could not be recorded")
	}
	armCtx, cancelArm := boundedContext(ctx, proxyHandshakeTimeout)
	err = lifecycle.ArmContext(armCtx, thread.ID)
	cancelArm()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "connector evidence could not be bound to the selected conversation")
	}
	onboardCtx, cancelOnboard := boundedContext(ctx, onboardingTimeout)
	member, _, err := manager.onboard(onboardCtx, controller, lifecycle, request.CommandID, "resume_observed", thread.ID, true)
	cancelOnboard()
	if err != nil {
		return manager.finishOnboardingError(ctx, request.CommandID, err)
	}
	settings := effectiveSettings(observation, preflight.AccountContext)
	if err = manager.publishAttach(profile, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the private Codex attach endpoint could not be published")
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &settings})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	manager.retainControl(done.ID, newManagedControl(profile, thread.ID, preflight.AccountContext, controller, plane, acquisition.owner, &acquisition.exit))
	retained = true
	planeRetained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func classifyEnrollmentResolution(err error) service.Outcome {
	var native *codex.ControllerError
	if errors.As(err, &native) && native.Method == "thread/read" && native.Code == -32600 && native.Message == "thread not found" {
		return failure("context_mismatch", "the exact native conversation could not be found")
	}
	if errors.As(err, &native) && native.DefiniteNoEffect {
		return failure("provider_unavailable", "the exact native conversation could not be read")
	}
	return failure("provider_unavailable", "the exact native conversation could not be read")
}

func (manager *NativeManager) finishEnrollmentPreEffectFailure(ctx context.Context, commandID, code, summary string) service.Outcome {
	clear := true
	if journal, found, err := manager.store.Journal(ctx, commandID); err == nil && found {
		if binding, err := manager.store.Get(ctx, journal.BindingID); err == nil {
			clear = binding.MemberID == "" && binding.PendingControlClaim == nil
		}
	}
	return manager.finishFailurePatch(ctx, commandID, "failed", code, summary, store.Patch{ClearNativeLocator: clear})
}

func requestedSettings(profile config.Profile, account string) store.Settings {
	sandbox, accountContext := profile.Sandbox, account
	return store.Settings{Model: textPointer(profile.Model), ReasoningEffort: textPointer(profile.ReasoningEffort), Sandbox: &sandbox, AccountContext: &accountContext}
}

package manager

import (
	"context"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (manager *NativeManager) acquire(ctx context.Context, request MutationRequest) service.Outcome {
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
	profile, _, err := decodeProfileSnapshot(binding.ProfileSnapshot)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the stored worker profile is invalid")
	}
	profile.Workspace = manager.config.Workspace
	// Exact resume inherits the native conversation's current defaults. The
	// initial profile and requested settings remain intent, not restore policy.
	if fresh {
		profile = clearedProfile(profile, binding)
	} else {
		profile.Model, profile.ReasoningEffort = "", ""
	}
	profile, err = prepareRuntime(ctx, manager.runtime, profile)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", "the pinned worker executables are unavailable")
	}
	if err = acquisition.beforeLaunch(ctx, false); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.runtime.Launch(launchCtx, acquisition.authority, profile)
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
		return acquisition.finishLaunchFailure(ctx, "Codex App Server could not be started")
	}
	retained := false
	defer func() {
		if !retained {
			acquisition.close(controller)
		}
	}()
	preflightCtx, cancelPreflight := boundedContext(ctx, controllerStartupTimeout)
	preflight, err := controller.Preflight(preflightCtx, preflightOptions(profile))
	cancelPreflight()
	if err != nil {
		outcome := preEffectOutcome(err)
		return manager.finishFailure(ctx, request.CommandID, outcome.Terminal, outcome.Code, outcome.Summary)
	}
	plane, err := manager.runtime.OpenControl(binding.ID)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "private connector control could not be initialized")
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
		return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", "the managed connector could not be configured")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	if !fresh {
		if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
			return manager.finishOwnershipError(ctx, request.CommandID, err)
		}
	}
	if !fresh {
		if err = plane.SetManagedContext(acquisition.context); err != nil {
			return manager.finishOwnershipError(ctx, request.CommandID, err)
		}
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the native resume boundary could not be recorded")
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	var observation codex.ControllerObservation
	if fresh {
		observation, err = controller.Start(resumeCtx, startOptions(profile, proxyConfig))
	} else {
		observation, err = controller.Resume(resumeCtx, resumeOptions(profile, binding.NativeLocator, proxyConfig))
	}
	cancelResume()
	if err != nil {
		return manager.finishNativeError(ctx, request.CommandID, err)
	}
	if fresh {
		binding.NativeLocator = observation.Thread.ID
		if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "reserved"); err != nil {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", err.Error())
		}
		if err = manager.recordFreshIdentity(ctx, request.CommandID, binding.SubjectNamespace, binding.NativeLocator); err != nil {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", err.Error())
		}
		if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
			return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", err.Error())
		}
		if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
			return manager.finishOwnershipError(ctx, request.CommandID, err)
		}
		if err = plane.SetManagedContext(acquisition.context); err != nil {
			return manager.finishOwnershipError(ctx, request.CommandID, err)
		}
	}
	if observation.Thread.ID != binding.NativeLocator {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "Codex resumed a different native conversation")
	}
	if err = plane.Bind(controller, binding.NativeLocator); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the native delivery controller could not be rebound to the pinned conversation")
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
	err = lifecycle.ArmContext(armCtx, binding.NativeLocator)
	cancelArm()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "connector evidence could not be bound to the pinned conversation")
	}
	onboardCtx, cancelOnboard := boundedContext(ctx, onboardingTimeout)
	member, _, err := manager.onboard(onboardCtx, controller, lifecycle, request.CommandID, "resume_observed", binding.NativeLocator, false)
	cancelOnboard()
	if err != nil {
		return manager.finishOnboardingError(ctx, request.CommandID, err)
	}
	if member != binding.MemberID {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the pinned conversation recovered a different Teamup member")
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
	manager.retainControl(done.ID, newManagedControl(profile, binding.NativeLocator, preflight.AccountContext, controller, plane, acquisition.owner, &acquisition.exit))
	retained = true
	planeRetained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) release(ctx context.Context, request MutationRequest) service.Outcome {
	binding, journal, replay, err := manager.store.Reserve(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision,
	})
	if err != nil {
		if errors.Is(err, store.ErrUnsafeState) {
			current, readErr := manager.store.Get(ctx, request.Input.BindingID)
			if readErr == nil {
				switch {
				case current.ControllerState == "ready" && current.TurnState == "working":
					return failure("turn_active", "the worker has an active native turn")
				case current.ControllerState == "starting" || current.ControllerState == "stopping":
					return failure("state_unknown", "the controller is changing state")
				}
			}
		}
		return storeFailure(err)
	}
	if replay || journal.Terminal != "" {
		return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	manager.mu.Lock()
	control := manager.controls[binding.ID]
	manager.mu.Unlock()
	if control == nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned controller handle is unavailable")
	}
	readCtx, cancelRead := boundedContext(ctx, releaseStepTimeout)
	thread, err := control.controller.Read(readCtx, binding.NativeLocator, false)
	cancelRead()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "native idleness could not be established")
	}
	if thread.Status.Type == "active" {
		return manager.finishFailure(ctx, request.CommandID, "failed", "turn_active", "the worker has an active native turn")
	}
	if thread.Status.Type != "idle" {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "native idleness could not be established")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "drain_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the connector drain boundary could not be recorded")
	}
	drainCtx, cancelDrain := boundedContext(ctx, releaseStepTimeout)
	drained, err := control.plane.Lifecycle().Drain(drainCtx)
	cancelDrain()
	if err != nil || !drained.Graceful {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the managed connector drain could not be established")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_requested", "drain_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the connector drain result could not be recorded")
	}
	idleCtx, cancelIdle := boundedContext(ctx, releaseStepTimeout)
	if control.observeExternal {
		thread, err = control.controller.Read(idleCtx, binding.NativeLocator, false)
	} else {
		thread, err = waitForIdleAfterDrain(idleCtx, control.controller, binding.NativeLocator)
	}
	cancelIdle()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "native idleness after connector drain could not be established")
	}
	if thread.Status.Type == "active" && control.observeExternal {
		return manager.finishFailure(ctx, request.CommandID, "failed", "turn_active", "an external client has an active native turn")
	}
	if thread.Status.Type != "idle" {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "native idleness after connector drain could not be established")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_observed", "controller_stop_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the controller stop boundary could not be recorded")
	}
	closeCtx, cancelClose := boundedContext(ctx, releaseStepTimeout)
	err = manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned controller shutdown could not be established")
	}
	manager.mu.Lock()
	delete(manager.controls, binding.ID)
	manager.mu.Unlock()
	_ = control.plane.Close()
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

// CloseOwned stops only controllers launched and retained by this manager
// lifetime. Native conversations and bindings are preserved.
func (manager *NativeManager) CloseOwned(ctx context.Context) error {
	// First stop the background reconcile: cancel it, admit no more, and wait for it within this shutdown bound.
	settleErr := manager.settles.close(ctx)
	manager.mu.Lock()
	controls := make([]*managedControl, 0, len(manager.controls))
	for id, controller := range manager.controls {
		controls = append(controls, controller)
		delete(manager.controls, id)
	}
	claudeControls := make([]*managedClaudeControl, 0, len(manager.claudeControls))
	for id, controller := range manager.claudeControls {
		claudeControls = append(claudeControls, controller)
		delete(manager.claudeControls, id)
	}
	copilotControls := make(map[string]*managedCopilotControl, len(manager.copilotControls))
	for id, controller := range manager.copilotControls {
		copilotControls[id] = controller
		delete(manager.copilotControls, id)
	}
	cursorControls := make(map[string]*managedCursorControl, len(manager.cursorControls))
	for id, controller := range manager.cursorControls {
		cursorControls[id] = controller
		delete(manager.cursorControls, id)
	}
	candidateControls := make(map[string]*managedCandidateACPControl, len(manager.candidateControls))
	for id, controller := range manager.candidateControls {
		candidateControls[id] = controller
		delete(manager.candidateControls, id)
	}
	openCodeControls := make([]*managedOpenCodeControl, 0, len(manager.openCodeControls))
	for id, controller := range manager.openCodeControls {
		openCodeControls = append(openCodeControls, controller)
		delete(manager.openCodeControls, id)
	}
	manager.mu.Unlock()
	var joined error
	for _, control := range controls {
		_, _ = control.plane.Lifecycle().Drain(ctx)
		joined = errors.Join(joined, manager.closeCapturedNative(ctx, control.controller, control.owner, control.exit))
		joined = errors.Join(joined, control.plane.Close())
	}
	for _, control := range claudeControls {
		_, _ = control.plane.Lifecycle().Drain(ctx)
		joined = errors.Join(joined, manager.closeCapturedNative(ctx, control.controller, control.owner, control.exit))
		joined = errors.Join(joined, control.plane.Close())
	}
	for id, control := range copilotControls {
		var closeErr error
		if control.bridge != nil {
			closeErr = control.bridge.Close(ctx)
		}
		if control.controller != nil {
			closeErr = errors.Join(closeErr, manager.closeCapturedNative(ctx, control.controller, control.owner, control.exit))
		}
		joined = errors.Join(joined, closeErr)
		if closeErr != nil {
			manager.mu.Lock()
			if manager.copilotControls[id] == nil {
				manager.copilotControls[id] = control
			}
			manager.mu.Unlock()
		}
	}
	for id, control := range cursorControls {
		var closeErr error
		if control.bridge != nil {
			closeErr = control.bridge.Close(ctx)
		}
		if control.controller != nil {
			closeErr = errors.Join(closeErr, manager.closeCapturedNative(ctx, control.controller, control.owner, control.exit))
		}
		joined = errors.Join(joined, closeErr)
		if closeErr != nil {
			manager.mu.Lock()
			if manager.cursorControls[id] == nil {
				manager.cursorControls[id] = control
			}
			manager.mu.Unlock()
		}
	}
	for id, control := range candidateControls {
		var closeErr error
		if control.bridge != nil {
			closeErr = control.bridge.Close(ctx)
		}
		if control.controller != nil {
			closeErr = errors.Join(closeErr, manager.closeCapturedNative(ctx, control.controller, control.owner, control.exit))
		}
		joined = errors.Join(joined, closeErr)
		if closeErr != nil {
			manager.mu.Lock()
			if manager.candidateControls[id] == nil {
				manager.candidateControls[id] = control
			}
			manager.mu.Unlock()
		}
	}
	for _, control := range openCodeControls {
		joined = errors.Join(joined, manager.closeCapturedNative(ctx, control.controller, control.owner, control.exit))
	}
	return errors.Join(joined, settleErr)
}

func waitForIdleAfterDrain(ctx context.Context, controller CodexController, threadID string) (codex.Thread, error) {
	const maximumWait = 2 * time.Second
	waitCtx, cancel := context.WithTimeout(ctx, maximumWait)
	defer cancel()
	for {
		thread, err := controller.Read(waitCtx, threadID, false)
		if err != nil || thread.Status.Type == "idle" {
			return thread, err
		}
		if thread.Status.Type != "active" {
			return thread, errors.New("native turn state is not recognized")
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return codex.Thread{}, waitCtx.Err()
		case <-timer.C:
		}
	}
}

var _ CodexController = (*codex.Controller)(nil)
var _ ClaudeController = (*claude.Controller)(nil)

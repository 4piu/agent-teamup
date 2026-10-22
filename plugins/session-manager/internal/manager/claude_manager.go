package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/google/uuid"
)

var claudeOnboardingNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://agent-teamup.local/claude-onboarding/v1"))

func (manager *NativeManager) spawnClaude(ctx context.Context, request SpawnRequest, profile config.Profile) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	profile, err := prepareRuntime(ctx, manager.claudeRuntime, profile)
	if err != nil {
		return failure("setup_required", "the Claude and Teamup executables could not be resolved")
	}
	snapshot, err := encodeProfileSnapshot(profile, "")
	if err != nil {
		return failure("internal_error", "the worker profile could not be recorded")
	}
	slot, err := manager.claudeLaunchGate().acquire(ctx)
	if err != nil {
		return failure("cancelled", "the Claude launch was cancelled while it waited for its turn")
	}
	defer slot.release()
	binding, journal, replay, err := manager.createSpawn(ctx, store.SpawnRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: claude.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: claude.SubjectNamespace, ProfileSnapshot: snapshot,
		ServiceContext: manager.currentStoreServiceContext(),
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, "worker.spawn", "")
	}
	if err = acquisition.registerBinding(ctx, binding.ID); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}

	sessionID := uuid.New().String()
	plane, err := manager.claudeRuntime.OpenControl(binding.ID, sessionID)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "private Claude control endpoints could not be initialized")
	}
	planeRetained := false
	defer func() {
		if !planeRetained {
			_ = plane.Close()
		}
	}()
	mcpConfig, err := manager.claudeRuntime.ProxyConfig(profile, binding.ID, sessionID, plane.Lifecycle().Path(), plane.DriverPath())
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", "the managed Claude connector could not be configured")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Claude creation boundary could not be recorded")
	}
	if err = acquisition.beforeLaunch(ctx, false); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	slot.started()
	controller, err := manager.claudeRuntime.LaunchNew(launchCtx, acquisition.authority, profile, sessionID, mcpConfig)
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
		return acquisition.finishLaunchFailure(ctx, "Claude stream could not be started")
	}
	controllerRetained := false
	defer func() {
		if !controllerRetained {
			acquisition.close(controller)
		}
	}()
	if controller.SessionID() != sessionID {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "Claude started a different native conversation")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	err = manager.store.SetNativeIdentity(persistCtx, request.CommandID, claude.SubjectNamespace, sessionID)
	cancelPersist()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the selected Claude conversation could not be durably recorded")
	}

	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if err = plane.SetManagedContext(acquisition.context); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if err = plane.Bind(controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the Claude driver could not bind the exact native conversation")
	}
	onboardCtx, cancelOnboard := boundedContext(ctx, onboardingTimeout)
	member, onboardErr := manager.onboardClaude(onboardCtx, controller, plane.Lifecycle(), request.CommandID, "native_identity_recorded", sessionID, true)
	cancelOnboard()
	if onboardErr != nil {
		return manager.finishClaudeOnboardingError(ctx, request.CommandID, onboardErr)
	}
	effective := effectiveClaudeSettings(profile)
	persistCtx, cancelPersist = persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	manager.retainClaudeControl(done.ID, &managedClaudeControl{controller: controller, plane: plane, owner: acquisition.owner, exit: &acquisition.exit})
	controllerRetained, planeRetained = true, true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) onboardClaude(ctx context.Context, controller ClaudeController, lifecycle ProxyLifecycle, commandID, phase, sessionID string, recordMember bool) (string, error) {
	correlation := uuid.NewSHA1(claudeOnboardingNamespace, []byte(commandID)).String()
	if err := manager.store.RecordCorrelation(ctx, commandID, phase, "onboarding_requested", correlation); err != nil {
		return "", &onboardingError{err: err, code: "state_unknown", summary: "the Claude onboarding correlation could not be recorded", outcomeUnknown: true}
	}
	type plainResult struct{ err error }
	armChannel := make(chan plainResult, 1)
	go func() { armChannel <- plainResult{err: lifecycle.ArmContext(ctx, sessionID)} }()
	type evidenceResult struct {
		value codexproxy.AttachEvidence
		err   error
	}
	evidenceChannel := make(chan evidenceResult, 1)
	go func() {
		value, err := lifecycle.AwaitAttach(ctx)
		evidenceChannel <- evidenceResult{value: value, err: err}
	}()

	onboardingText := claudeOnboardingText(sessionID)
	record := manager.beginOnboardingRecord(ctx, commandID, sessionID, correlation, onboardingText)
	receipt, err := controller.Submit(ctx, correlation, onboardingText)
	if err != nil {
		native, isNative := claude.AsControllerError(err)
		record.fault(ctx, isNative && native.DefiniteNoEffect, "native_not_executed", err.Error())
		return "", classifyClaudeOnboardingError(err)
	}
	if receipt.MessageID != correlation || receipt.SessionID != sessionID || receipt.State != "queued" {
		record.uncertain(ctx, "Claude returned a queued receipt that does not match the onboarding command")
		return "", &onboardingError{code: "state_unknown", summary: "Claude returned mismatched onboarding acceptance", outcomeUnknown: true}
	}
	record.admitted(ctx, "", false)
	// The command is the worker's active turn once Claude starts it.
	if starter, ok := controller.(interface {
		WaitStarted(context.Context, string) (claude.Receipt, error)
	}); ok && record.active() {
		startCtx, stopWatching := context.WithCancel(ctx)
		defer stopWatching()
		go func() {
			if _, err := starter.WaitStarted(startCtx, correlation); err == nil {
				record.started(context.Background())
			}
		}()
	}
	type terminalResult struct {
		value claude.Result
		err   error
	}
	terminalChannel := make(chan terminalResult, 1)
	go func() {
		value, waitErr := controller.WaitResult(ctx, correlation)
		if waitErr == nil {
			disposition, native := turnlog.FromClaude(value.Subtype, value.TerminalReason, value.IsError, value.LifecycleState)
			record.ended(context.Background(), turnlog.Terminal{Disposition: disposition, NativeTerminal: native})
		} else if native, isNative := claude.AsControllerError(waitErr); isNative && native.Kind == claude.ErrorTransport {
			record.ended(context.Background(), turnlog.Terminal{Disposition: turnlog.ConnectionLost, Error: native.Message})
		} else if isNative && native.Kind == claude.ErrorTimeout {
			record.deadline(ctx)
		}
		terminalChannel <- terminalResult{value: value, err: waitErr}
	}()

	armed, attached, terminal := false, false, false
	member := ""
	for !armed || !attached || !terminal {
		select {
		case result := <-armChannel:
			if result.err != nil {
				return "", &onboardingError{err: result.err, code: "setup_required", summary: "the Claude connector could not be fenced to the native conversation"}
			}
			armed = true
		case result := <-evidenceChannel:
			if result.err != nil {
				return "", &onboardingError{err: result.err, code: "setup_required", summary: "the Claude connector did not prove attachment"}
			}
			if result.value.ThreadID != sessionID || result.value.NativeSubject != sessionID {
				return "", &onboardingError{code: "context_mismatch", summary: "the Claude connector attached to a different native conversation"}
			}
			member = result.value.MemberID
			if recordMember {
				persistCtx, cancelPersist := persistenceContext(ctx)
				err = manager.store.RecordMemberEvidence(persistCtx, commandID, member)
				cancelPersist()
				if err != nil {
					return "", &onboardingError{err: err, code: "state_unknown", summary: "the Claude connector identity evidence could not be recorded", outcomeUnknown: true}
				}
			}
			attached = true
		case result := <-terminalChannel:
			if result.err != nil {
				return "", &onboardingError{err: result.err, code: "state_unknown", summary: "the Claude onboarding outcome could not be established", outcomeUnknown: true}
			}
			if result.value.MessageID != correlation || result.value.SessionID != sessionID {
				return "", &onboardingError{code: "state_unknown", summary: "Claude returned a mismatched onboarding result", outcomeUnknown: true}
			}
			if result.value.IsError {
				code := string(result.value.FailureCode())
				return "", &onboardingError{code: code, summary: claudeFailureSummary(result.value.Text)}
			}
			terminal = true
		case <-ctx.Done():
			record.deadline(ctx)
			return "", &onboardingError{err: ctx.Err(), code: "state_unknown", summary: fmt.Sprintf("the Claude onboarding evidence deadline elapsed (fenced=%t attached=%t turn_finished=%t)", armed, attached, terminal), outcomeUnknown: true}
		}
	}
	return member, nil
}

// maxClaudeFailureExcerpt bounds the part of Claude's own failure text kept in a failure summary.
const maxClaudeFailureExcerpt = 200

// claudeFailureSummary is the summary of a failed Claude onboarding: "Claude: " and the first line of Claude's result text,
// at most maxClaudeFailureExcerpt bytes at a character boundary with control characters removed. An empty excerpt keeps the
// fixed text.
func claudeFailureSummary(text string) string {
	const fixed = "Claude could not complete managed onboarding"
	// Normalise CRLF, take the first logical line (before any trimming, so a blank first line is blank), remove control
	// characters, then trim.
	line, _, _ := strings.Cut(strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\r\n", "\n"), "\n")
	line = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, line))
	if len(line) > maxClaudeFailureExcerpt {
		cut := maxClaudeFailureExcerpt
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		line = strings.TrimSpace(line[:cut])
	}
	if line == "" {
		return fixed
	}
	return "Claude: " + line
}

func claudeOnboardingText(sessionID string) string {
	return fmt.Sprintf("Call the Teamup attach tool exactly once with native_subject set to %s. After attachment succeeds, review the room's current context and finish this onboarding turn with a brief READY response. Do not wait for future messages or begin project work in this turn; directed tasks will be delivered separately. %s", sessionID, askUserInstruction)
}

func classifyClaudeOnboardingError(err error) *onboardingError {
	if native, ok := claude.AsControllerError(err); ok && (native.OutcomeUnknown || !native.DefiniteNoEffect) {
		return &onboardingError{err: err, code: "state_unknown", summary: "the Claude onboarding request outcome is unknown", outcomeUnknown: true}
	}
	return &onboardingError{err: err, code: "provider_unavailable", summary: "Claude rejected the onboarding request before effect"}
}

func (manager *NativeManager) finishClaudeOnboardingError(ctx context.Context, commandID string, err error) service.Outcome {
	var onboarding *onboardingError
	if !errors.As(err, &onboarding) {
		return manager.finishFailure(ctx, commandID, "outcome_unknown", "state_unknown", "the Claude onboarding outcome is unknown")
	}
	terminal := "failed"
	if onboarding.outcomeUnknown {
		terminal = "outcome_unknown"
	}
	return manager.finishFailure(ctx, commandID, terminal, onboarding.code, onboarding.summary)
}

func effectiveClaudeSettings(profile config.Profile) store.Settings {
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	sandbox := profile.Sandbox
	return store.Settings{Model: textPointer(profile.Model), ReasoningEffort: textPointer(profile.ReasoningEffort), Sandbox: &sandbox, ObservedAt: &observed}
}

func (manager *NativeManager) acquireClaude(ctx context.Context, request MutationRequest) service.Outcome {
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	launchAttempted := false
	defer func() {
		// No native acquisition was invoked on this branch. This is definite
		// no-writer evidence, not an inference from a failed launch receipt.
		if !launchAttempted && acquisition.bindingID != "" {
			manager.ownershipBeforeNativeLaunch(acquisition.bindingID, acquisition.commandID, acquisition.owner)
		}
	}()
	// Wait for this launch's turn before anything is reserved: the worker stays idle while it waits, so a Pause or a stop
	// in the meantime simply wins, and the reservation below then refuses.
	slot, err := manager.claudeLaunchGate().acquire(ctx)
	if err != nil {
		return failure("cancelled", "the Claude launch was cancelled while it waited for its turn")
	}
	defer slot.release()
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
	profile, err := decodeClaudeProfileSnapshot(binding.ProfileSnapshot)
	if err != nil || binding.AdapterID != claude.AdapterID || binding.SubjectNamespace != claude.SubjectNamespace {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the stored Claude worker profile is invalid")
	}
	profile.Workspace = manager.config.Workspace
	if fresh {
		profile = clearedProfile(profile, binding)
	} else {
		profile.Model, profile.ReasoningEffort = "", ""
	}
	profile, err = prepareRuntime(ctx, manager.claudeRuntime, profile)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", "the Claude and Teamup executables are unavailable")
	}
	if fresh {
		binding.NativeLocator = uuid.New().String()
	}
	plane, err := manager.claudeRuntime.OpenControl(binding.ID, binding.NativeLocator)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "private Claude control endpoints could not be initialized")
	}
	planeRetained := false
	defer func() {
		if !planeRetained {
			_ = plane.Close()
		}
	}()
	mcpConfig, err := manager.claudeRuntime.ProxyConfig(profile, binding.ID, binding.NativeLocator, plane.Lifecycle().Path(), plane.DriverPath())
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", "the managed Claude connector could not be configured")
	}
	if !fresh {
		if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
			return manager.finishOwnershipError(ctx, request.CommandID, err)
		}
		if err = plane.SetManagedContext(acquisition.context); err != nil {
			return manager.finishOwnershipError(ctx, request.CommandID, err)
		}
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "resume_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Claude resume boundary could not be recorded")
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	if err = acquisition.beforeLaunch(ctx, false); err != nil {
		cancelLaunch()
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	launchAttempted = true
	slot.started()
	var controller ClaudeController
	if fresh {
		controller, err = manager.claudeRuntime.LaunchNew(launchCtx, acquisition.authority, profile, binding.NativeLocator, mcpConfig)
	} else {
		controller, err = manager.claudeRuntime.LaunchResume(launchCtx, acquisition.authority, profile, binding.NativeLocator, mcpConfig)
	}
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
		return acquisition.finishLaunchFailure(ctx, "the exact Claude stream could not be resumed")
	}
	controllerRetained := false
	defer func() {
		if !controllerRetained {
			acquisition.close(controller)
		}
	}()
	if controller.SessionID() != binding.NativeLocator {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "Claude resumed a different native conversation")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "process_observation_failed", err.Error())
	}
	if fresh {
		// The chosen UUID is only an intent until LaunchNew proves it created
		// that conversation. Pre-launch refusals keep the cleared locator empty
		// so a later start creates a conversation rather than resuming a phantom.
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
			if request.Operation == "worker.clear" {
				// A created conversation whose ownership was refused is not a
				// resume target. Prove its writer stopped before settling Clear's
				// successful boundary and discarding this attempted native identity.
				if closeErr := acquisition.close(controller); closeErr != nil {
					return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the unsuccessful Claude restart could not be confirmed stopped")
				}
				controllerRetained = true // Already closed with exit proof above.
			}
			return manager.finishOwnershipError(ctx, request.CommandID, err)
		}
		if err = plane.SetManagedContext(acquisition.context); err != nil {
			return manager.finishOwnershipError(ctx, request.CommandID, err)
		}
	}
	if err = plane.Bind(controller); err != nil {
		if request.Operation == "worker.clear" {
			if closeErr := acquisition.close(controller); closeErr != nil {
				return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the unsuccessful Claude restart could not be confirmed stopped")
			}
			controllerRetained = true // The authoritative conversation remains pinned.
		}
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the Claude driver could not bind the resumed conversation")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "resume_requested", "resume_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the exact Claude resume result could not be recorded")
	}
	onboardCtx, cancelOnboard := boundedContext(ctx, onboardingTimeout)
	member, onboardErr := manager.onboardClaude(onboardCtx, controller, plane.Lifecycle(), request.CommandID, "resume_observed", binding.NativeLocator, false)
	cancelOnboard()
	if onboardErr != nil {
		return manager.finishClaudeOnboardingError(ctx, request.CommandID, onboardErr)
	}
	if member != binding.MemberID {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the pinned Claude conversation recovered a different Teamup member")
	}
	effective := effectiveClaudeSettings(profile)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	manager.retainClaudeControl(done.ID, &managedClaudeControl{controller: controller, plane: plane, owner: acquisition.owner, exit: &acquisition.exit})
	controllerRetained, planeRetained = true, true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) releaseClaude(ctx context.Context, request MutationRequest) service.Outcome {
	binding, journal, replay, err := manager.store.Reserve(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision,
	})
	if err != nil {
		if errors.Is(err, store.ErrUnsafeState) {
			current, readErr := manager.store.Get(ctx, request.Input.BindingID)
			if readErr == nil && current.ControllerState == "ready" && current.TurnState == "working" {
				return failure("turn_active", "the Claude worker has an active native turn")
			}
		}
		return storeFailure(err)
	}
	if replay || journal.Terminal != "" {
		return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	manager.mu.Lock()
	control := manager.claudeControls[binding.ID]
	manager.mu.Unlock()
	if control == nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned Claude controller handle is unavailable")
	}
	if !control.controller.Idle() {
		return manager.finishFailure(ctx, request.CommandID, "failed", "turn_active", "the Claude worker has a queued or active native turn")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "drain_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the Claude connector drain boundary could not be recorded")
	}
	drainCtx, cancelDrain := boundedContext(ctx, releaseStepTimeout)
	drained, err := control.plane.Lifecycle().Drain(drainCtx)
	cancelDrain()
	if err != nil || !drained.Graceful {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Claude connector drain could not be established")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_requested", "drain_observed"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Claude connector drain result could not be recorded")
	}
	idleCtx, cancelIdle := boundedContext(ctx, releaseStepTimeout)
	err = control.controller.WaitIdle(idleCtx)
	cancelIdle()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "Claude idleness after connector drain could not be established")
	}
	if err = manager.store.Advance(ctx, request.CommandID, "drain_observed", "controller_stop_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Claude controller stop boundary could not be recorded")
	}
	closeCtx, cancelClose := boundedContext(ctx, releaseStepTimeout)
	err = manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the owned Claude controller shutdown could not be established")
	}
	manager.mu.Lock()
	delete(manager.claudeControls, binding.ID)
	manager.mu.Unlock()
	if err = control.plane.Close(); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the private Claude control endpoints could not be removed")
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func decodeClaudeProfileSnapshot(raw []byte) (config.Profile, error) {
	var snapshot profileSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Profile.Adapter != config.ClaudeAdapterID {
		return config.Profile{}, errors.New("invalid stored Claude profile snapshot")
	}
	return snapshot.Profile, nil
}

package manager

import (
	"context"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// ReconcileRestart fences observations from the prior manager lifetime. It may
// briefly resume an exact recorded conversation to read durable evidence, but
// never sends input, restores a worker online, or creates a conversation.
func (manager *NativeManager) ReconcileRestart(ctx context.Context) error {
	manager.restartOnce.Do(func() {
		manager.launchLifetime.ended.Store(true)
		manager.launchLifetime = &launchLifetime{}
		manager.restartErr = manager.reconcileRestart(ctx)
	})
	return manager.restartErr
}

func (manager *NativeManager) reconcileRestart(ctx context.Context) error {
	// Work holds come first, before any effect: re-open the hold of every
	// unsettled episode, then release what recovery proves settled.
	if err := manager.restoreWorkHolds(ctx); err != nil {
		return fmt.Errorf("restore work holds: %w", err)
	}
	if err := manager.reconcileLaunchAttempts(ctx); err != nil {
		return err
	}
	if err := manager.store.SettleInterruptedAttempts(ctx); err != nil {
		return fmt.Errorf("settle interrupted cleanup attempts: %w", err)
	}
	if err := manager.sweepWorkHolds(ctx); err != nil {
		return fmt.Errorf("reconcile work holds: %w", err)
	}
	manager.reconcileControlCleanup(ctx)
	if err := manager.reconcileTurnLog(ctx); err != nil {
		return fmt.Errorf("reconcile turn log: %w", err)
	}
	affected, err := manager.store.BeginRestartReconciliation(ctx)
	if err != nil {
		return err
	}
	manager.reconcileNativeProcesses(ctx)
	for {
		journals, listErr := manager.store.ListIncompleteJournals(ctx, 1000)
		if listErr != nil {
			return listErr
		}
		if len(journals) == 0 {
			break
		}
		for _, journal := range journals {
			binding, getErr := manager.store.Get(ctx, journal.BindingID)
			if getErr != nil {
				return getErr
			}
			if journal.Operation == "controller.pause" {
				if _, reconcileErr := manager.store.MarkPauseCommandUnknown(ctx, journal.CommandID, "manager_restarted", "Pause fence status requires reconciliation after manager restart"); reconcileErr != nil {
					return reconcileErr
				}
				continue
			}
			if journal.Operation == "controller.stop-task" {
				terminal, code, summary := "failed", "provider_unavailable", "the manager stopped before submitting the native interrupt"
				if journal.Phase == "interrupt_requested" {
					terminal, code, summary = "outcome_unknown", "state_unknown", "the manager stopped after the exact interrupt may have been submitted"
				}
				if _, reconcileErr := manager.store.CompleteStopTask(ctx, journal.CommandID, terminal, code, summary); reconcileErr != nil {
					return reconcileErr
				}
				continue
			}
			if journal.Operation == "controller.acquire" && journal.Phase == "resume_attached" && binding.PauseState == "resuming" {
				if markErr := manager.store.MarkResumeCommandUnknown(ctx, journal.CommandID, "manager_restarted", "the exact controller was lost before resume could be finalized"); markErr != nil {
					return markErr
				}
				// A transient core failure is not grounds to kill this manager and
				// its other workers. The durable unknown journal is retried by the
				// background reconciler after startup.
				_ = manager.reconcilePreparedResume(ctx, binding, journal.CommandID)
				continue
			}
			evidence, patch := manager.restartDisposition(ctx, journal, binding)
			if _, reconcileErr := manager.store.ReconcileAbandoned(ctx, journal.CommandID, evidence, patch); reconcileErr != nil {
				return reconcileErr
			}
		}
		if len(journals) < 1000 {
			break
		}
	}
	prepared, err := manager.store.ListUncertainPreparedResumes(ctx)
	if err != nil {
		return err
	}
	for _, journal := range prepared {
		binding, getErr := manager.store.Get(ctx, journal.BindingID)
		if getErr != nil {
			return getErr
		}
		if binding.PauseState == "resuming" {
			_ = manager.reconcilePreparedResume(ctx, binding, journal.CommandID)
		}
	}
	for _, prior := range affected {
		current, getErr := manager.store.Get(ctx, prior.ID)
		if getErr != nil {
			return getErr
		}
		if current.PauseState == "pausing" {
			if _, reconcileErr := manager.store.MarkPauseError(ctx, current.ID, current.Revision, "manager_restarted", "the previous native task outcome and controller exit were not observed"); reconcileErr != nil {
				return reconcileErr
			}
			continue
		}
		if current.PauseState != "none" {
			continue
		}
		if current.ActiveCommandID == "" && current.ControllerState == "unknown" && (current.ControlOwner == nil || current.ControlOwner.ControlMode == "byoc") {
			record, recorded, processErr := manager.store.NativeProcess(ctx, current.ID)
			// A missing capture can mean the manager crashed after launch.
			// Only the exact recorded acquisition can establish absence here.
			if processErr != nil || !recorded || !record.Exited {
				continue
			}
			if _, reconcileErr := manager.store.ReconcileRecordedControllerAbsent(ctx, current.ID, current.Revision, record.AcquisitionID); reconcileErr != nil {
				return reconcileErr
			}
		}
	}
	manager.reconcileNativeProcesses(ctx)
	if err := manager.sweepWorkHolds(ctx); err != nil {
		return fmt.Errorf("reconcile work holds: %w", err)
	}
	return nil
}

func (manager *NativeManager) restartDisposition(ctx context.Context, journal store.Journal, binding store.Binding) (store.Evidence, store.Patch) {
	if attempts, err := manager.store.ListWorkerLaunchAttempts(ctx); err != nil {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the prior launch evidence could not be read")
	} else {
		for _, a := range attempts {
			if a.BindingID == binding.ID {
				return store.EvidenceUnknown, restartFailurePatch("state_unknown", "a prior launched process remains an unresolved cleanup obligation")
			}
		}
	}
	if journal.Operation == "controller.release" {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the manager restarted without verified native controller termination")
	}
	if journal.Operation == "worker.clear" {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the manager restarted during Clear; the saved conversation boundary is kept and nothing is repeated")
	}
	if binding.PendingControlClaim != nil || (binding.ControlOwner != nil && binding.ControlOwner.ControlMode == "managed") {
		patch := restartFailurePatch("state_unknown", "the prior native writer's termination has not been verified")
		if journal.Operation == "worker.configure" && journal.Phase != "reserved" {
			patch.ClearEffectiveSettings = true
		}
		return store.EvidenceUnknown, patch
	}
	if journal.Phase == "reserved" {
		patch := restartFailurePatch("manager_restarted", "the manager stopped before submitting the native operation")
		if journal.Operation == "worker.enroll" {
			patch.ClearNativeLocator = true
		}
		return store.EvidenceNoEffect, patch
	}
	if journal.Operation == "worker.configure" {
		patch := restartFailurePatch("state_unknown", "the manager stopped after the native settings update may have taken effect")
		patch.ClearEffectiveSettings = true
		patch.ConfigureControllerAbsent = binding.ControlOwner == nil || binding.ControlOwner.ControlMode == "byoc"
		return store.EvidenceUnknown, patch
	}
	if journal.Operation != "worker.spawn" && journal.Operation != "worker.enroll" {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the manager stopped after the native operation may have taken effect")
	}
	if journal.Operation == "worker.spawn" && journal.Phase == "native_identity_recorded" && journal.CorrelationKey == "" {
		patch := restartFailurePatch("provider_unavailable", "the provisional zero-turn conversation was lost with its controller")
		unavailable, idle := "unavailable", "idle"
		patch.ConversationState, patch.TurnState = &unavailable, &idle
		return store.EvidenceNoEffect, patch
	}
	if journal.Phase != "attachment_observed" || binding.NativeLocator == "" || binding.MemberID == "" || journal.CorrelationKey == "" {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the manager stopped before durable onboarding and member evidence could be proven")
	}
	if binding.AdapterID != codex.AdapterID {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the adapter cannot yet reconcile completed onboarding after manager restart")
	}
	return manager.reconcileAttachedCreation(ctx, journal, binding)
}

func (manager *NativeManager) reconcileAttachedCreation(ctx context.Context, journal store.Journal, binding store.Binding) (evidence store.Evidence, patch store.Patch) {
	acquisition := nativeAcquisition{manager: manager, commandID: journal.CommandID, bindingID: binding.ID}
	if err := acquisition.registerBinding(ctx, binding.ID); err != nil {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the binding registration could not be confirmed for inspection")
	}
	if previous, found, err := manager.store.NativeProcess(ctx, binding.ID); err != nil || found && !previous.Exited {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the previous native submitter has not been proved absent")
	}
	profile, _, err := decodeProfileSnapshot(binding.ProfileSnapshot)
	if err != nil {
		return store.EvidenceUnknown, restartFailurePatch("context_mismatch", "the stored worker profile cannot reconcile the partial worker creation")
	}
	profile.Workspace = manager.config.Workspace
	profile.Model, profile.ReasoningEffort = "", ""
	profile, err = prepareRuntime(ctx, manager.runtime, profile)
	if err != nil {
		return store.EvidenceUnknown, restartFailurePatch("setup_required", "the pinned worker executables are unavailable for reconciliation")
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	if err = acquisition.beforeLaunch(ctx, true); err != nil {
		cancelLaunch()
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the inspection process attempt could not be recorded")
	}
	controller, err := manager.runtime.Launch(launchCtx, acquisition.authority, profile)
	acquisition.launchError = err
	cancelLaunch()
	defer func() {
		var closeErr error
		if controller != nil {
			closeCtx, cancelClose := boundedContext(context.Background(), releaseStepTimeout)
			closeErr = manager.closeCapturedNative(closeCtx, controller, nil, &acquisition.exit)
			cancelClose()
		}
		if finishErr := acquisition.finishLaunchAttempt(); closeErr != nil || finishErr != nil {
			evidence, patch = store.EvidenceUnknown, restartFailurePatch("state_unknown", "the exact inspection process termination could not be recorded")
		}
	}()
	if controller != nil {
		if captureErr := acquisition.captureProcess(controller); captureErr != nil {
			return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the inspection process identity could not be captured")
		}
	}
	if err != nil || controller == nil {
		return store.EvidenceUnknown, restartFailurePatch("provider_unavailable", "Codex App Server could not inspect the partial worker creation")
	}
	preflightCtx, cancelPreflight := boundedContext(ctx, controllerStartupTimeout)
	preflight, err := controller.Preflight(preflightCtx, preflightOptions(profile))
	cancelPreflight()
	if err != nil {
		outcome := preEffectOutcome(err)
		return store.EvidenceUnknown, restartFailurePatch(outcome.Code, outcome.Summary)
	}
	readCtx, cancelRead := boundedContext(ctx, controllerStartupTimeout)
	thread, err := controller.Read(readCtx, binding.NativeLocator, true)
	cancelRead()
	if err != nil {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the partial onboarding state could not be read")
	}
	turn, found, err := codex.FindDurableUserItem(thread, journal.CorrelationKey)
	if err != nil || !found {
		return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the durable onboarding correlation could not be proven")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	settings := store.Settings{Model: stringCopy(thread.Model), ReasoningEffort: stringCopy(thread.ReasoningEffort), Sandbox: textPointer(profile.Sandbox), AccountContext: textPointer(preflight.AccountContext), ObservedAt: &now}
	member := binding.MemberID
	if turn.Status == "completed" && thread.Status.Type == "idle" {
		return store.EvidenceSuccess, store.Patch{MemberID: &member, EffectiveSettings: &settings, RecoveredControllerAbsent: true}
	}
	if turn.Status == "failed" || turn.Status == "interrupted" {
		patch := restartFailurePatch("provider_unavailable", "the durable onboarding turn did not complete successfully")
		available, idle, none, unknown := "available", "idle", "none", "unknown"
		patch.ConversationState, patch.TurnState, patch.ControllerState, patch.AttachmentState = &available, &idle, &none, &unknown
		patch.MemberID, patch.EffectiveSettings = &member, &settings
		return store.EvidenceNoEffect, patch
	}
	return store.EvidenceUnknown, restartFailurePatch("state_unknown", "the durable onboarding turn remains unresolved")
}

func restartFailurePatch(code, summary string) store.Patch {
	patch := store.Patch{FailureCode: code, FailureSummary: summary}
	applyFailureProjection(&patch, code)
	return patch
}

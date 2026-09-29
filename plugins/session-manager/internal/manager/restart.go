package manager

import (
	"context"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// ReconcileRestart fences observations from the prior manager lifetime. It may
// briefly resume an exact recorded conversation to read durable evidence, but
// never sends input, restores a worker online, or creates a conversation.
func (manager *NativeManager) ReconcileRestart(ctx context.Context) error {
	affected, err := manager.store.BeginRestartReconciliation(ctx)
	if err != nil {
		return err
	}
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
			evidence, patch := manager.restartDisposition(ctx, journal, binding)
			if _, reconcileErr := manager.store.ReconcileAbandoned(ctx, journal.CommandID, evidence, patch); reconcileErr != nil {
				return reconcileErr
			}
		}
		if len(journals) < 1000 {
			break
		}
	}
	for _, prior := range affected {
		current, getErr := manager.store.Get(ctx, prior.ID)
		if getErr != nil {
			return getErr
		}
		if current.ActiveCommandID == "" && current.ControllerState == "unknown" {
			if _, reconcileErr := manager.store.ReconcileControllerAbsent(ctx, current.ID, current.Revision, store.EvidenceOwnedProcessAbsent); reconcileErr != nil {
				return reconcileErr
			}
		}
	}
	return nil
}

func (manager *NativeManager) restartDisposition(ctx context.Context, journal store.Journal, binding store.Binding) (store.Evidence, store.Patch) {
	if journal.Operation == "controller.release" {
		return store.EvidenceSuccess, store.Patch{}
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
		patch.ConfigureControllerAbsent = true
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

func (manager *NativeManager) reconcileAttachedCreation(ctx context.Context, journal store.Journal, binding store.Binding) (store.Evidence, store.Patch) {
	profile, expectedAccount, err := decodeProfileSnapshot(binding.ProfileSnapshot)
	if err != nil {
		return store.EvidenceUnknown, restartFailurePatch("context_mismatch", "the stored worker profile cannot reconcile the partial worker creation")
	}
	profile.Workspace = manager.config.Workspace
	profile, err = manager.runtime.Prepare(profile)
	if err != nil {
		return store.EvidenceUnknown, restartFailurePatch("setup_required", "the pinned worker executables are unavailable for reconciliation")
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.runtime.Launch(launchCtx, profile)
	cancelLaunch()
	if err != nil {
		return store.EvidenceUnknown, restartFailurePatch("provider_unavailable", "Codex App Server could not inspect the partial worker creation")
	}
	defer func() {
		closeCtx, cancelClose := boundedContext(context.Background(), releaseStepTimeout)
		_ = controller.Close(closeCtx)
		cancelClose()
	}()
	preflightCtx, cancelPreflight := boundedContext(ctx, controllerStartupTimeout)
	preflight, err := controller.Preflight(preflightCtx, preflightOptions(profile))
	cancelPreflight()
	if err != nil {
		outcome := preEffectOutcome(err)
		return store.EvidenceUnknown, restartFailurePatch(outcome.Code, outcome.Summary)
	}
	if preflight.AccountContext != expectedAccount {
		return store.EvidenceUnknown, restartFailurePatch("context_mismatch", "the provider account cannot inspect the pinned worker context")
	}
	resumeCtx, cancelResume := boundedContext(ctx, controllerStartupTimeout)
	observation, err := controller.Resume(resumeCtx, resumeOptions(profile, binding.NativeLocator, nil))
	cancelResume()
	if err != nil {
		_, code, summary := classifyNativeEffect(err)
		return store.EvidenceUnknown, restartFailurePatch(code, summary)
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
	settings := effectiveSettings(observation, preflight.AccountContext)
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

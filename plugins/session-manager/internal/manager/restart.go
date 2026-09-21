package manager

import (
	"context"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// ReconcileRestart fences observations from the prior manager lifetime and
// resolves only phases whose result follows from the owned App Server's
// parent-death contract. It never starts, resumes, or prompts a conversation.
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
			evidence, code, summary := restartDisposition(journal)
			patch := store.Patch{FailureCode: code, FailureSummary: summary}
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

func restartDisposition(journal store.Journal) (store.Evidence, string, string) {
	if journal.Operation == "controller.release" {
		return store.EvidenceSuccess, "", ""
	}
	if journal.Phase == "reserved" {
		return store.EvidenceNoEffect, "manager_restarted", "the manager stopped before submitting the native operation"
	}
	return store.EvidenceUnknown, "state_unknown", "the manager stopped after the native operation may have taken effect"
}

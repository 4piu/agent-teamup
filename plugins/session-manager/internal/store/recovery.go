package store

import (
	"context"
	"database/sql"
	"errors"
)

// ListRecoveryCandidates returns offline desired-running bindings whose one
// automatic attempt has not yet been consumed. Reserve performs the complete
// eligibility check atomically; this unbounded private list is only a
// scheduling hint and cannot starve a later recoverable binding behind healthy
// workers or an arbitrary page limit.
func (s *Store) ListRecoveryCandidates(ctx context.Context) ([]Binding, error) {
	rows, err := s.db.QueryContext(ctx, bindingSelect+` WHERE desired_running=1 AND recovery_attempt_consumed=0
AND controller_state='none' AND turn_state='idle' AND attachment_state='unknown' AND pause_state='none'
AND active_command_id IS NULL AND pending_control_claim IS NULL AND pending_owner_release IS NULL
AND binding_state NOT IN ('removing','removed')
AND json_extract(control_owner,'$.control_mode')='byoc'
AND EXISTS(SELECT 1 FROM native_processes
 WHERE native_processes.binding_id=bindings.id AND native_processes.exited=1
 AND native_processes.acquisition_id=bindings.desired_source_acquisition_id)
ORDER BY created_at,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bindings []Binding
	for rows.Next() {
		binding, scanErr := scanBinding(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		bindings = append(bindings, binding)
	}
	return bindings, rows.Err()
}

// SuppressMismatchedRecovery durably invalidates intent inherited from a
// different service lifetime. A later explicit successful acquire may
// establish fresh intent under the supplied authority.
func (s *Store) SuppressMismatchedRecovery(ctx context.Context, current ServiceContext) error {
	if err := validateServiceContext(current); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE bindings SET desired_running=0,recovery_attempt_consumed=0
WHERE desired_running=1 AND (service_id<>? OR enablement_revision<>? OR intentional_stop_count<>?)`,
		current.ServiceID, current.EnablementRevision, current.IntentionalStopCount)
	return err
}

// PromoteForServerStart marks running intent on every binding the on
// setting brings back: active, not paused, without running intent, and
// owned under the current service ID and enablement revision. It stamps the
// current context, as Resume does, so SuppressMismatchedRecovery keeps the
// intent and recovery accepts it. A binding owned under an older enablement
// (a Turn off and on since) could never pass recovery, so it stays cleared.
// It returns the number of bindings promoted.
func (s *Store) PromoteForServerStart(ctx context.Context, current ServiceContext) (int64, error) {
	if err := validateServiceContext(current); err != nil {
		return 0, err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE bindings SET desired_running=1,recovery_attempt_consumed=0,
service_id=?,enablement_revision=?,intentional_stop_count=?
WHERE desired_running=0 AND pause_state='none' AND binding_state NOT IN ('removing','removed')
AND desired_source_acquisition_id IS NOT NULL
AND json_extract(control_owner,'$.service_id')=? AND json_extract(control_owner,'$.enablement_revision')=?`,
		current.ServiceID, current.EnablementRevision, current.IntentionalStopCount,
		current.ServiceID, current.EnablementRevision)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func recoveryEligibleTx(ctx context.Context, tx *sql.Tx, binding Binding, request MutationRequest) error {
	if request.ServiceContext == nil || !binding.DesiredRunning || binding.RecoveryAttemptConsumed ||
		binding.DesiredSourceAcquisitionID != request.SourceAcquisitionID ||
		binding.ServiceID != request.ServiceContext.ServiceID ||
		binding.EnablementRevision != request.ServiceContext.EnablementRevision ||
		binding.IntentionalStopCount != request.ServiceContext.IntentionalStopCount {
		return ErrUnsafeState
	}
	if binding.NativeLocator == "" || binding.MemberID == "" || binding.BindingState != "managed" ||
		binding.ConversationState != "available" || binding.ControllerState != "none" || binding.TurnState != "idle" ||
		binding.AttachmentState != "unknown" || binding.PauseState != "none" || binding.ActiveCommandID != "" ||
		binding.PendingControlClaim != nil || binding.PendingOwnerRelease != nil || binding.ControlOwner == nil ||
		binding.ControlOwner.ControlMode != "byoc" || binding.ControlOwner.BindingID != binding.ID ||
		binding.ControlOwner.AcquisitionID != request.SourceAcquisitionID || binding.ControlOwner.ServiceID != request.ServiceContext.ServiceID ||
		binding.ControlOwner.EnablementRevision != request.ServiceContext.EnablementRevision {
		return ErrUnsafeState
	}
	record, found, err := nativeProcessTx(ctx, tx, binding.ID)
	if err != nil {
		return err
	}
	if !found || !record.Exited || record.AcquisitionID != request.SourceAcquisitionID {
		return ErrUnsafeState
	}
	return nil
}

func validateServiceContext(value ServiceContext) error {
	if !validText(value.ServiceID, 132) || value.EnablementRevision < 1 || value.IntentionalStopCount < 0 {
		return errors.New("invalid service context")
	}
	return nil
}

func serviceContextValues(value *ServiceContext) (string, int64, int64, bool) {
	if value == nil {
		return "", 0, 0, false
	}
	return value.ServiceID, value.EnablementRevision, value.IntentionalStopCount, true
}

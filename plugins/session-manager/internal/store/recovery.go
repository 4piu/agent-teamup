package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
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
// setting brings back: without running intent and recoverable now, by the
// same check recovery applies, under the current service ID and enablement
// revision. It stamps the current context, as Resume does, so
// SuppressMismatchedRecovery keeps the intent and recovery accepts it.
// Promotion therefore never sets intent that recovery would refuse; a
// binding owned under an older enablement (a Turn off and on since) stays
// cleared. It returns the number of bindings promoted.
func (s *Store) PromoteForServerStart(ctx context.Context, current ServiceContext) (int64, error) {
	if err := validateServiceContext(current); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, bindingSelect+` WHERE desired_running=0 AND pause_state='none' AND binding_state='managed' ORDER BY created_at,id`)
	if err != nil {
		return 0, err
	}
	var candidates []Binding
	for rows.Next() {
		binding, scanErr := scanBinding(rows)
		if scanErr != nil {
			rows.Close()
			return 0, scanErr
		}
		candidates = append(candidates, binding)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	var promoted int64
	for _, binding := range candidates {
		if err := recoverableTx(ctx, tx, binding, current.ServiceID, current.EnablementRevision); errors.Is(err, ErrUnsafeState) {
			continue
		} else if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE bindings SET desired_running=1,recovery_attempt_consumed=0,
service_id=?,enablement_revision=?,intentional_stop_count=? WHERE id=? AND desired_running=0`,
			current.ServiceID, current.EnablementRevision, current.IntentionalStopCount, binding.ID); err != nil {
			return 0, err
		}
		promoted++
	}
	return promoted, tx.Commit()
}

// recoveryEligibleTx checks one automatic recovery reservation: the
// binding's running intent and recorded context must match the request, and
// the binding must be recoverable now.
func recoveryEligibleTx(ctx context.Context, tx *sql.Tx, binding Binding, request MutationRequest) error {
	if request.ServiceContext == nil || !binding.DesiredRunning || binding.RecoveryAttemptConsumed ||
		binding.DesiredSourceAcquisitionID != request.SourceAcquisitionID ||
		binding.ServiceID != request.ServiceContext.ServiceID ||
		binding.EnablementRevision != request.ServiceContext.EnablementRevision ||
		binding.IntentionalStopCount != request.ServiceContext.IntentionalStopCount {
		return ErrUnsafeState
	}
	return recoverableTx(ctx, tx, binding, request.ServiceContext.ServiceID, request.ServiceContext.EnablementRevision)
}

// recoverableTx is the one eligibility predicate recovery and promotion
// share: an idle managed binding with an available conversation, handed back
// by the exact owner of its source acquisition under the given service and
// enablement, whose recorded native process for that acquisition has exited.
func recoverableTx(ctx context.Context, tx *sql.Tx, binding Binding, serviceID string, enablementRevision int64) error {
	source := binding.DesiredSourceAcquisitionID
	if source == "" || binding.NativeLocator == "" || binding.MemberID == "" || binding.BindingState != "managed" ||
		binding.ConversationState != "available" || binding.ControllerState != "none" || binding.TurnState != "idle" ||
		binding.AttachmentState != "unknown" || binding.PauseState != "none" || binding.ActiveCommandID != "" ||
		binding.PendingControlClaim != nil || binding.PendingOwnerRelease != nil || binding.ControlOwner == nil ||
		binding.ControlOwner.ControlMode != "byoc" || binding.ControlOwner.BindingID != binding.ID ||
		binding.ControlOwner.AcquisitionID != source || binding.ControlOwner.ServiceID != serviceID ||
		binding.ControlOwner.EnablementRevision != enablementRevision {
		return ErrUnsafeState
	}
	record, found, err := nativeProcessTx(ctx, tx, binding.ID)
	if err != nil {
		return err
	}
	if !found || !record.Exited || record.AcquisitionID != source {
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

// RecoveryStates answers, for the given bindings, whether the one automatic restart each got is still the latest word on
// it. It is one query for all of them, however many there are. The journal table is read in full for those bindings: it
// has no index but its primary key, and holds a few rows per binding per day.
//
// A binding is in the answer, with the failed attempt, when the newest manager_recovery controller.acquire journal for its
// current source acquisition ended failed or outcome_unknown and no later acquire or release journal succeeded. "Later"
// is the journals' own order: target revision, then journal ID. The journal's updated_at is for display only. A binding
// with nothing outstanding is absent.
func (s *Store) RecoveryStates(ctx context.Context, bindingIDs []string) (map[string]*Recovery, error) {
	out := map[string]*Recovery{}
	if len(bindingIDs) == 0 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(bindingIDs)), ",")
	args := make([]any, len(bindingIDs))
	for i, id := range bindingIDs {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `SELECT j.binding_id,j.operation,j.origin,j.terminal,j.failure_code,j.failure_summary,j.updated_at,
COALESCE(j.source_acquisition_id,''),COALESCE(b.desired_source_acquisition_id,'')
FROM journals j JOIN bindings b ON b.id=j.binding_id
WHERE j.binding_id IN (`+marks+`) AND j.operation IN ('controller.acquire','controller.release')
ORDER BY j.binding_id,j.target_revision,j.command_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var bindingID, operation, origin, terminal, code, summary, updated, source, desired string
		if err := rows.Scan(&bindingID, &operation, &origin, &terminal, &code, &summary, &updated, &source, &desired); err != nil {
			return nil, err
		}
		switch {
		case origin == JournalOriginManagerRecovery && operation == "controller.acquire" && source == desired:
			// The newest recovery attempt of this source acquisition decides: failed is outstanding; anything else is not.
			delete(out, bindingID)
			if terminal == "failed" || terminal == "outcome_unknown" {
				state := "failed"
				if terminal == "outcome_unknown" {
					state = "uncertain"
				}
				if summary == "" {
					summary = "the automatic restart did not complete"
				}
				if code == "" {
					code = "state_unknown"
				}
				out[bindingID] = &Recovery{State: state, Code: code, Summary: summary, At: updated}
			}
		case terminal == "succeeded":
			// A later successful acquire or release (an owner's Resume, or a release that found nothing to do) settles it.
			delete(out, bindingID)
		}
	}
	return out, rows.Err()
}

// ClearForServerStart applies the host's off policy once, before recovery.
func (s *Store) ClearForServerStart(ctx context.Context, current ServiceContext) (int64, error) {
	if err := validateServiceContext(current); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE bindings SET desired_running=0,recovery_attempt_consumed=0 WHERE binding_state='managed' AND desired_running=1")
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

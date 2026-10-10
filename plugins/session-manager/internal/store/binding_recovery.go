package store

import (
	"context"
	"errors"
	"time"
)

func (s *Store) ReconcileAbandoned(ctx context.Context, commandID string, evidence Evidence, patch Patch) (Binding, error) {
	if evidence != EvidenceNoEffect && evidence != EvidenceSuccess && evidence != EvidenceUnknown {
		return Binding{}, errors.New("explicit reconciliation evidence required")
	}
	terminal := "failed"
	if evidence == EvidenceSuccess {
		terminal = "succeeded"
	}
	if evidence == EvidenceUnknown {
		terminal = "outcome_unknown"
	}
	return s.Complete(ctx, commandID, terminal, patch)
}

// BeginRestartReconciliation invalidates process-local observations from a
// previous manager lifetime. It deliberately preserves reservations and
// journals: an in-flight native effect must be reconciled through its journal,
// not made runnable merely because the owning process disappeared.
func (s *Store) BeginRestartReconciliation(ctx context.Context) ([]Binding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, bindingSelect+` WHERE controller_state IN ('starting','ready','stopping') OR turn_state='working' OR attachment_state IN ('pending','online') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var affected []Binding
	for rows.Next() {
		binding, scanErr := scanBinding(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		affected = append(affected, binding)
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	for index := range affected {
		binding := &affected[index]
		result, updateErr := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,controller_state='unknown',turn_state='unknown',attachment_state='unknown',availability_code='unknown',availability_observed_at=?,updated_at=? WHERE id=? AND revision=?`, stamp, stamp, binding.ID, binding.Revision)
		if updateErr != nil {
			return nil, updateErr
		}
		if count, _ := result.RowsAffected(); count != 1 {
			return nil, ErrRevision
		}
		binding.Revision++
		binding.ControllerState = "unknown"
		binding.TurnState = "unknown"
		binding.AttachmentState = "unknown"
		binding.AvailabilityCode = "unknown"
		binding.UpdatedAt, _ = time.Parse(time.RFC3339Nano, stamp)
		binding.AvailabilityObservedAt = &binding.UpdatedAt
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return affected, nil
}

// ReconcileControllerAbsent clears one non-reserved controller only after the
// caller has proved that the exact manager-owned process is absent. Active
// commands must finish first so their native-effect boundary remains explicit.
func (s *Store) ReconcileControllerAbsent(ctx context.Context, bindingID string, expectedRevision int64, evidence ControllerAbsenceEvidence) (Binding, error) {
	return s.reconcileControllerAbsent(ctx, bindingID, expectedRevision, evidence, "")
}

// ReconcileRecordedControllerAbsent consumes only verified exit evidence from
// the latest physical acquisition, atomically with the controller-state change.
func (s *Store) ReconcileRecordedControllerAbsent(ctx context.Context, bindingID string, expectedRevision int64, acquisitionID string) (Binding, error) {
	if acquisitionID == "" {
		return Binding{}, errors.New("captured acquisition identity is required")
	}
	return s.reconcileControllerAbsent(ctx, bindingID, expectedRevision, EvidenceOwnedProcessAbsent, acquisitionID)
}

func (s *Store) reconcileControllerAbsent(ctx context.Context, bindingID string, expectedRevision int64, evidence ControllerAbsenceEvidence, acquisitionID string) (Binding, error) {
	if bindingID == "" || expectedRevision < 1 || evidence != EvidenceOwnedProcessAbsent {
		return Binding{}, errors.New("explicit controller absence evidence is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if acquisitionID != "" {
		record, found, recordErr := nativeProcessTx(ctx, tx, bindingID)
		if recordErr != nil {
			return Binding{}, recordErr
		}
		if !found || record.AcquisitionID != acquisitionID || !record.Exited {
			return Binding{}, ErrCommandConflict
		}
	}
	if binding.Revision != expectedRevision {
		return Binding{}, ErrRevision
	}
	if binding.ActiveCommandID != "" {
		return Binding{}, ErrReserved
	}
	if binding.ControllerState != "unknown" || binding.TurnState != "unknown" || binding.AttachmentState != "unknown" {
		return Binding{}, ErrUnsafeState
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,controller_state='none',turn_state='idle',availability_summary=NULL,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND controller_state='unknown' AND turn_state='unknown' AND attachment_state='unknown'`, stamp, binding.ID, binding.Revision)
	if err != nil {
		return Binding{}, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, ErrRevision
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, binding.ID)
}

// ReconcileUnexpectedControllerExit records only the process fact proved by a
// retained controller's Done signal. The exact conversation and member remain
// unchanged; no native operation is started. A revision change means another
// operation already owns the binding and must perform its own reconciliation.
func (s *Store) ReconcileUnexpectedControllerExit(ctx context.Context, bindingID string, expectedRevision int64, evidence ControllerAbsenceEvidence) (Binding, error) {
	if bindingID == "" || expectedRevision < 1 || evidence != EvidenceOwnedProcessAbsent {
		return Binding{}, errors.New("explicit controller absence evidence is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if binding.Revision != expectedRevision {
		return Binding{}, ErrRevision
	}
	if binding.ActiveCommandID != "" {
		return Binding{}, ErrReserved
	}
	if binding.ControllerState != "ready" && binding.ControllerState != "unknown" {
		return Binding{}, ErrUnsafeState
	}
	if binding.TurnState != "idle" && binding.TurnState != "working" && binding.TurnState != "unknown" {
		return Binding{}, ErrUnsafeState
	}
	nowTime := time.Now().UTC()
	stamp := nowTime.Format(time.RFC3339Nano)
	const code = "controller_exited"
	const summary = "the managed controller exited unexpectedly"
	turnState := "idle"
	pauseState := binding.PauseState
	if pauseState == "pausing" || pauseState == "fencing" {
		turnState = "unknown"
	}
	if pauseState == "pausing" {
		pauseState = "error"
	}
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,controller_state='none',turn_state=?,pause_state=?,attachment_state='unknown',availability_code='unknown',availability_observed_at=?,last_failure_at=?,last_failure_code=?,last_failure_summary=?,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND controller_state IN ('ready','unknown') AND turn_state IN ('idle','working','unknown')`, turnState, pauseState, stamp, stamp, code, summary, stamp, binding.ID, binding.Revision)
	if err != nil {
		return Binding{}, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, ErrRevision
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, binding.ID)
}

// ReconcileLiveObservation records one authoritative read from a retained
// managed controller. It changes only volatile native state: requested
// settings, profile identity, member identity, and conversation identity are
// deliberately immutable here. Callers must fence the durable revision and
// their process-local controller generation independently.
//
// Optional native settings remain null when unreadable. Task-state evidence
// is independent of model/effort metadata; a known native task can retain an
// observation timestamp without manufacturing a complete settings pair.
func (s *Store) ReconcileLiveObservation(ctx context.Context, bindingID string, expectedRevision int64, turnState string, effective *Settings) (Binding, error) {
	if bindingID == "" || len(bindingID) > 128 || expectedRevision < 1 {
		return Binding{}, errors.New("valid binding and revision are required")
	}
	if turnState != "idle" && turnState != "working" && turnState != "unknown" {
		return Binding{}, errors.New("invalid live turn observation")
	}
	if turnState == "unknown" {
		if effective != nil {
			return Binding{}, errors.New("unknown live observation cannot retain effective settings")
		}
	} else if effective == nil || validateEffectiveObservation(*effective) != nil {
		return Binding{}, errors.New("a valid effective settings observation is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if binding.Revision != expectedRevision {
		return Binding{}, ErrRevision
	}
	if binding.ActiveCommandID != "" {
		return Binding{}, ErrReserved
	}
	if binding.NativeLocator == "" || binding.MemberID == "" || binding.BindingState != "managed" ||
		binding.ConversationState != "available" || binding.ControllerState != "ready" || binding.AttachmentState != "online" {
		return Binding{}, ErrUnsafeState
	}

	availability := "unknown"
	if turnState == "idle" {
		availability = "ready"
	} else if turnState == "working" {
		availability = "busy"
	}
	unchanged := binding.TurnState == turnState && binding.AvailabilityCode == availability
	if effective == nil {
		unchanged = unchanged && settingsEqual(binding.EffectiveSettings, Settings{})
	} else {
		unchanged = unchanged && binding.EffectiveSettings.ObservedAt != nil && settingsAxesEqual(binding.EffectiveSettings, *effective)
	}
	if unchanged {
		return binding, nil
	}

	settings := Settings{}
	if effective != nil {
		settings = *effective
	}
	nowTime := time.Now().UTC()
	stamp := nowTime.Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,turn_state=?,availability_code=?,availability_observed_at=?,effective_model=NULLIF(?,''),effective_reasoning_effort=NULLIF(?,''),effective_sandbox=NULLIF(?,''),effective_account_context=NULLIF(?,''),effective_settings_observed_at=NULLIF(?,''),updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND binding_state='managed' AND conversation_state='available' AND controller_state='ready' AND attachment_state='online'`,
		turnState, availability, stamp, nullableSetting(settings.Model), nullableSetting(settings.ReasoningEffort), nullableSetting(settings.Sandbox), nullableSetting(settings.AccountContext), nullableSetting(settings.ObservedAt), stamp, binding.ID, binding.Revision)
	if err != nil {
		return Binding{}, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, ErrRevision
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, binding.ID)
}

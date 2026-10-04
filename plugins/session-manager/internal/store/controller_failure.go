package store

import (
	"context"
	"errors"
	"time"
)

// RecordControllerCleanupFailure records unavailable control, never process
// absence. The caller also fences its retained in-process controller generation.
func (s *Store) RecordControllerCleanupFailure(ctx context.Context, bindingID string, expectedRevision int64, acquisitionID, summary string) (Binding, error) {
	if bindingID == "" || expectedRevision < 1 || !validText(summary, 1024) {
		return Binding{}, errors.New("valid binding, revision and cleanup failure summary are required")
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
	record, recorded, err := nativeProcessTx(ctx, tx, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if recorded && (acquisitionID == "" || record.AcquisitionID != acquisitionID) {
		return Binding{}, ErrCommandConflict
	}
	if binding.ControlOwner != nil && binding.ControlOwner.ControlMode == "managed" && binding.ControlOwner.AcquisitionID != acquisitionID {
		return Binding{}, ErrCommandConflict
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
	const code = "controller_cleanup_unconfirmed"
	if binding.ControllerState == "unknown" && binding.TurnState == "unknown" && binding.AttachmentState == "unknown" &&
		binding.AvailabilityCode == "unknown" && binding.AvailabilitySummary == summary &&
		binding.LastFailure != nil && binding.LastFailure.Code == code && binding.LastFailure.Summary == summary {
		return binding, nil
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,controller_state='unknown',turn_state='unknown',attachment_state='unknown',availability_code='unknown',availability_summary=?,availability_observed_at=?,last_failure_at=?,last_failure_code=?,last_failure_summary=?,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND controller_state IN ('ready','unknown')`, summary, stamp, stamp, code, summary, stamp, bindingID, expectedRevision)
	if err != nil {
		return Binding{}, err
	}
	if changed, err := result.RowsAffected(); err != nil {
		return Binding{}, err
	} else if changed != 1 {
		return Binding{}, ErrRevision
	}
	if err := tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, bindingID)
}

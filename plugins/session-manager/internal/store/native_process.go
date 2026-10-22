package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// NativeProcessRecord is private lifecycle evidence for one physical acquisition.
// Exited records verified process absence, not a journal or logical room result.
type NativeProcessRecord struct {
	BindingID, CommandID, AcquisitionID string
	Identity                            nativeprocess.Identity
	Exited                              bool
}

// RecordNativeProcess must precede native effects and is bound to the active
// acquisition reservation. It never overwrites an unexited earlier writer.
func (s *Store) RecordNativeProcess(ctx context.Context, bindingID, commandID string, identity nativeprocess.Identity) error {
	return s.recordNativeProcess(ctx, bindingID, commandID, identity, "", ReservationAttempt{})
}

func (s *Store) TransferWorkerLaunch(ctx context.Context, attemptID string, owner ReservationAttempt, bindingID, commandID string, identity nativeprocess.Identity) error {
	if attemptID == "" {
		return ErrPhase
	}
	return s.recordNativeProcess(ctx, bindingID, commandID, identity, attemptID, owner)
}

func (s *Store) recordNativeProcess(ctx context.Context, bindingID, commandID string, identity nativeprocess.Identity, attemptID string, owner ReservationAttempt) error {
	if !identity.Valid() {
		return errors.New("invalid native process identity")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return err
	}
	journal, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return err
	}
	if !found || journal.BindingID != binding.ID ||
		(journal.Operation != "worker.spawn" && journal.Operation != "worker.enroll" && journal.Operation != "controller.acquire" && journal.Operation != "worker.clear") {
		return ErrCommandConflict
	}
	if binding.ActiveCommandID != commandID || journal.Terminal != "" {
		return ErrReserved
	}
	acquisitionID := AcquisitionID(journal)
	previous, found, err := nativeProcessTx(ctx, tx, bindingID)
	if err != nil {
		return err
	}
	if found {
		if previous.AcquisitionID == acquisitionID {
			if previous.CommandID != commandID || previous.Identity != identity {
				return ErrCommandConflict
			}
			// Exact replay must not clear a previously verified exit.
			if attemptID != "" {
				if err := transferWorkerLaunchTx(ctx, tx, attemptID, owner, bindingID, commandID, identity); err != nil {
					return err
				}
				return tx.Commit()
			}
			return nil
		}
		if !previous.Exited {
			return ErrAlreadyAcquired
		}
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_processes(binding_id,command_id,acquisition_id,identity,exited) VALUES(?,?,?,?,0)
ON CONFLICT(binding_id) DO UPDATE SET command_id=excluded.command_id,acquisition_id=excluded.acquisition_id,identity=excluded.identity,exited=0`, bindingID, commandID, acquisitionID, encoded); err != nil {
		return err
	}
	if attemptID != "" {
		if err := transferWorkerLaunchTx(ctx, tx, attemptID, owner, bindingID, commandID, identity); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) NativeProcess(ctx context.Context, bindingID string) (NativeProcessRecord, bool, error) {
	return scanNativeProcess(s.db.QueryRowContext(ctx, nativeProcessSelect, bindingID))
}

// MarkNativeProcessExited accepts only the captured acquisition correlation.
// An old callback cannot mark a replacement writer exited.
func (s *Store) MarkNativeProcessExited(ctx context.Context, bindingID, acquisitionID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE native_processes SET exited=1 WHERE binding_id=? AND acquisition_id=?`, bindingID, acquisitionID)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrCommandConflict
	}
	return nil
}

// RecordNativeProcessProblem explains unresolved recovery without changing
// lifecycle evidence or disturbing a healthy controller.
func (s *Store) RecordNativeProcessProblem(ctx context.Context, bindingID, acquisitionID, summary string) error {
	if !validText(summary, 1024) {
		return errors.New("invalid native process problem summary")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	record, found, err := nativeProcessTx(ctx, tx, bindingID)
	if err != nil {
		return err
	}
	if !found || record.AcquisitionID != acquisitionID {
		return ErrCommandConflict
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bindings SET availability_summary=? WHERE id=? AND controller_state='unknown' AND availability_summary IS NOT ?`, summary, bindingID, summary); err != nil {
		return err
	}
	return tx.Commit()
}

const nativeProcessSelect = `SELECT binding_id,command_id,acquisition_id,identity,exited FROM native_processes WHERE binding_id=?`

func nativeProcessTx(ctx context.Context, tx *sql.Tx, bindingID string) (NativeProcessRecord, bool, error) {
	return scanNativeProcess(tx.QueryRowContext(ctx, nativeProcessSelect, bindingID))
}

func scanNativeProcess(row scanner) (NativeProcessRecord, bool, error) {
	var record NativeProcessRecord
	var encoded []byte
	if err := row.Scan(&record.BindingID, &record.CommandID, &record.AcquisitionID, &encoded, &record.Exited); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return NativeProcessRecord{}, false, nil
		}
		return NativeProcessRecord{}, false, err
	}
	if err := json.Unmarshal(encoded, &record.Identity); err != nil {
		return NativeProcessRecord{}, false, err
	}
	if !record.Identity.Valid() {
		return NativeProcessRecord{}, false, errors.New("invalid stored native process identity")
	}
	return record, true, nil
}

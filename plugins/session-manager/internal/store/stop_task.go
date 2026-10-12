package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var ErrUnresolvedStop = errors.New("a previous Stop task has an unknown native outcome in this Pause")

// ReserveStopTask is independent of the already completed Pause command. The
// active command reservation and revision advance prevent background release
// and an already captured live observation from changing this binding while
// one exact interrupt is being prepared.
func (s *Store) ReserveStopTask(ctx context.Context, request MutationRequest) (Binding, Journal, bool, error) {
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if request.Operation != "controller.stop-task" || request.BindingID == "" || request.ExpectedRevision < 1 {
		return Binding{}, Journal{}, false, errors.New("invalid stop-task request")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	defer tx.Rollback()
	if journal, found, err := getJournalTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	} else if found {
		if journal.InputDigest != request.InputDigest || journal.Operation != request.Operation || journal.BindingID != request.BindingID || journal.TargetRevision != request.ExpectedRevision {
			return Binding{}, journal, false, ErrCommandConflict
		}
		binding, err := getBindingTx(ctx, tx, journal.BindingID)
		return binding, journal, true, err
	}
	binding, err := getBindingTx(ctx, tx, request.BindingID)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if removalFenced(binding) {
		return Binding{}, Journal{}, false, ErrWorkerRemoving
	}
	if binding.Revision != request.ExpectedRevision {
		return Binding{}, Journal{}, false, ErrRevision
	}
	if binding.ActiveCommandID != "" {
		return Binding{}, Journal{}, false, ErrReserved
	}
	if binding.AdapterID != "codex-app-server" || binding.BindingState != "managed" || binding.PauseState != "pausing" || binding.PauseFenceRevision < 1 || binding.ControllerState != "ready" || binding.NativeLocator == "" || binding.MemberID == "" {
		return Binding{}, Journal{}, false, ErrUnsafeState
	}
	// An earlier Stop with an unknown native outcome may still take effect.
	// A new command in the same Pause episode must not target that turn again.
	pauseJournal, found, err := getJournalTx(ctx, tx, binding.PauseCommandID)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if !found || pauseJournal.Operation != "controller.pause" || pauseJournal.BindingID != binding.ID {
		return Binding{}, Journal{}, false, ErrUnsafeState
	}
	var unresolved int
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM journals WHERE binding_id=? AND operation='controller.stop-task' AND terminal='outcome_unknown' AND target_revision>?)`, binding.ID, pauseJournal.TargetRevision).Scan(&unresolved); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if unresolved != 0 {
		return Binding{}, Journal{}, false, ErrUnresolvedStop
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,active_command_id=?,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND pause_state='pausing'`, request.CommandID, now, binding.ID, binding.Revision)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, Journal{}, false, ErrReserved
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,created_at,updated_at,core_authority_epoch) VALUES(?,?,?,?,?,'reserved',?,?,?)`, request.CommandID, request.InputDigest, request.Operation, binding.ID, binding.Revision, now, now, coreAuthority(ctx))
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, Journal{}, false, err
	}
	updated, err := s.Get(ctx, binding.ID)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	journal, _, err := s.Journal(ctx, request.CommandID)
	return updated, journal, false, err
}

// PinStopTask records the sole active native turn before the interrupt can be
// submitted. Only the reserved command may cross this phase boundary.
func (s *Store) PinStopTask(ctx context.Context, commandID, turnID string) error {
	if turnID == "" || len(turnID) > 256 {
		return errors.New("exact turn ID is required")
	}
	return s.advanceStopTask(ctx, commandID, "reserved", "target_pinned", turnID)
}

// MarkStopTaskSubmitted is persisted before the native call. A crash from this
// point is unknown, even if the request may not yet have left this process.
func (s *Store) MarkStopTaskSubmitted(ctx context.Context, commandID string) error {
	return s.advanceStopTask(ctx, commandID, "target_pinned", "interrupt_requested", "")
}

func (s *Store) advanceStopTask(ctx context.Context, commandID, from, to, turnID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A cut-off command makes no further ordinary progress.
	if err := requireUncutTx(ctx, tx, commandID); err != nil {
		return err
	}
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if j.Operation != "controller.stop-task" || j.Terminal != "" || j.Phase != from {
		return ErrPhase
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	if b.ActiveCommandID != commandID || b.PauseState != "pausing" {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if to == "target_pinned" {
		_, err = tx.ExecContext(ctx, `UPDATE journals SET phase=?,correlation_key=?,updated_at=? WHERE command_id=? AND phase=? AND terminal=''`, to, turnID, now, commandID, from)
	} else {
		if j.CorrelationKey == "" {
			return ErrPhase
		}
		_, err = tx.ExecContext(ctx, `UPDATE journals SET phase=?,updated_at=? WHERE command_id=? AND phase=? AND terminal=''`, to, now, commandID, from)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// CompleteStopTask never changes the Pause fence or controller ownership.
// A successful receipt is legal only after the exact native terminal proof;
// callers supply that proof by selecting terminal=succeeded.
func (s *Store) CompleteStopTask(ctx context.Context, commandID, terminal, code, summary string) (Binding, error) {
	if terminal != "succeeded" && terminal != "failed" && terminal != "outcome_unknown" {
		return Binding{}, errors.New("invalid stop-task terminal")
	}
	if terminal == "succeeded" && (code != "" || summary != "") {
		return Binding{}, errors.New("success cannot contain failure")
	}
	if terminal != "succeeded" && (code == "" || summary == "") {
		return Binding{}, errors.New("stop-task failure evidence required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return Binding{}, err
	}
	if !found {
		return Binding{}, ErrNotFound
	}
	if j.Operation != "controller.stop-task" || j.Terminal != "" {
		return Binding{}, ErrPhase
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return Binding{}, err
	}
	if b.ActiveCommandID != commandID {
		return Binding{}, ErrPhase
	}
	if terminal == "succeeded" && (j.Phase != "interrupt_requested" || j.CorrelationKey == "" || b.PauseState != "pausing") {
		return Binding{}, ErrPhase
	}
	b.ActiveCommandID = ""
	b.UpdatedAt = time.Now().UTC()
	now := b.UpdatedAt.Format(time.RFC3339Nano)
	var result []byte
	revision := b.Revision
	if terminal == "succeeded" {
		b.Revision++
		b.TurnState = "unknown" // Another direct native turn can begin after the terminal notification.
		b.AvailabilityCode = "unknown"
		result, err = json.Marshal(b.Projection())
		if err != nil {
			return Binding{}, err
		}
		revision = b.Revision
		_, err = tx.ExecContext(ctx, `UPDATE bindings SET active_command_id=NULL,revision=?,turn_state='unknown',availability_code='unknown',updated_at=? WHERE id=? AND active_command_id=?`, revision, now, b.ID, commandID)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE bindings SET active_command_id=NULL,updated_at=? WHERE id=? AND active_command_id=?`, now, b.ID, commandID)
	}
	if err != nil {
		return Binding{}, err
	}
	reportPending := 0
	if terminal != "outcome_unknown" {
		reportPending = 1
	}
	_, err = tx.ExecContext(ctx, `UPDATE journals SET phase='terminal',terminal=?,result=?,failure_code=?,failure_summary=?,resulting_revision=?,report_pending=?,updated_at=? WHERE command_id=? AND terminal=''`, terminal, result, code, summary, revision, reportPending, now, commandID)
	if err != nil {
		return Binding{}, err
	}
	if err = recordTerminalTx(ctx, tx, commandID, j.Phase); err != nil {
		return Binding{}, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	if s.afterReceiptCommit != nil {
		s.afterReceiptCommit(commandID)
	}
	return b, nil
}

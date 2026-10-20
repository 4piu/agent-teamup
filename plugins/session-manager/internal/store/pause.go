package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// ResumeRecoveryToken is bounded by the core's 128-byte operation-token
// limit, even when a service command uses the full accepted ID length.
func ResumeRecoveryToken(commandID string) string {
	digest := sha256.Sum256([]byte(commandID))
	return "resume-recover-" + hex.EncodeToString(digest[:])
}

// MarkResumeCommandUnknown settles the original service receipt without
// claiming that core release occurred. The binding remains resuming and is
// reconciled separately; a later result must never rewrite this receipt to
// success.
func (s *Store) MarkResumeCommandUnknown(ctx context.Context, commandID, code, summary string) error {
	if code == "" || summary == "" {
		return errors.New("resume uncertainty evidence is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE journals SET terminal='outcome_unknown',failure_code=?,failure_summary=?,report_pending=0,updated_at=? WHERE command_id=? AND operation='controller.acquire' AND phase='resume_attached' AND terminal=''`, code, summary, time.Now().UTC().Format(time.RFC3339Nano), commandID)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count == 1 {
		if err := recordTerminalTx(ctx, tx, commandID, ""); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err := tx.Rollback(); err != nil {
		return err
	}
	j, found, err := s.Journal(ctx, commandID)
	if err != nil {
		return err
	}
	if found && j.Operation == "controller.acquire" && j.Phase == "resume_attached" && j.Terminal == "outcome_unknown" {
		return nil
	}
	return ErrPhase
}

// ListUncertainPreparedResumes is used by the background reconciler only
// after the request has durably ended as outcome_unknown. A newly prepared
// resume whose original request is still running is never raced by it.
func (s *Store) ListUncertainPreparedResumes(ctx context.Context) ([]Journal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT command_id FROM journals WHERE operation='controller.acquire' AND phase='resume_attached' AND terminal='outcome_unknown' ORDER BY created_at,command_id`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	result := make([]Journal, 0, len(ids))
	for _, id := range ids {
		journal, found, err := s.Journal(ctx, id)
		if err != nil {
			return nil, err
		}
		if found {
			result = append(result, journal)
		}
	}
	return result, nil
}

// ReservePause records intent before the manager contacts the chat core. The
// command reservation is held only for the short fence step, never for the
// native task's remaining lifetime.
func (s *Store) ReservePause(ctx context.Context, request MutationRequest) (Binding, Journal, bool, error) {
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if request.Operation != "controller.pause" || request.BindingID == "" || request.ExpectedRevision < 1 {
		return Binding{}, Journal{}, false, errors.New("invalid pause request")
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
	if binding.ActiveCommandID != "" || binding.PauseState != "none" {
		return Binding{}, Journal{}, false, ErrReserved
	}
	// A cached unknown turn state (a failed turn leaves it so) is admitted: Pause fences delivery first, and its exact
	// native read then decides. Everything else that makes the binding safe to pause must still hold.
	if binding.BindingState != "managed" || binding.ControllerState != "ready" || binding.MemberID == "" || binding.NativeLocator == "" ||
		(binding.TurnState != "idle" && binding.TurnState != "working" && binding.TurnState != "unknown") {
		return Binding{}, Journal{}, false, ErrUnsafeState
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,pause_state='fencing',pause_command_id=?,pause_token=?,pause_fence_expected_revision=-1,active_command_id=?,desired_running=0,recovery_attempt_consumed=0,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND pause_state='none'`, request.CommandID, request.CommandID, request.CommandID, now, binding.ID, binding.Revision)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,created_at,updated_at,core_authority_epoch) VALUES(?,?,?,?,?,'fencing',?,?,?)`, request.CommandID, request.InputDigest, request.Operation, binding.ID, binding.Revision, now, now, coreAuthority(ctx))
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

// SetPauseFenceExpectation pins the core revision before the first effectful
// fence call. The same revision is reused after an ambiguous HTTP response.
func (s *Store) SetPauseFenceExpectation(ctx context.Context, commandID string, revision int64) (Binding, error) {
	if revision < 0 {
		return Binding{}, errors.New("invalid fence revision")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	// A cut-off command makes no further ordinary progress.
	if err := requireUncutTx(ctx, tx, commandID); err != nil {
		return Binding{}, err
	}
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return Binding{}, err
	}
	if !found {
		return Binding{}, ErrNotFound
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return Binding{}, err
	}
	if b.PauseState != "fencing" || b.PauseCommandID != commandID {
		return Binding{}, ErrPhase
	}
	if b.PauseFenceExpectedRevision >= 0 {
		if b.PauseFenceExpectedRevision != revision {
			return Binding{}, ErrRevision
		}
		return b, nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `UPDATE bindings SET pause_fence_expected_revision=?,revision=revision+1,updated_at=? WHERE id=? AND pause_state='fencing' AND pause_command_id=? AND pause_fence_expected_revision=-1`, revision, now, b.ID, commandID)
	if err != nil {
		return Binding{}, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, b.ID)
}

// ConfirmPauseFence produces the successful prompt receipt after the core's
// committed fence has been observed with this exact token and revision.
func (s *Store) ConfirmPauseFence(ctx context.Context, commandID string, fencedRevision int64) (Binding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	// A cut-off command makes no further ordinary progress.
	if err := requireUncutTx(ctx, tx, commandID); err != nil {
		return Binding{}, err
	}
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return Binding{}, err
	}
	if !found {
		return Binding{}, ErrNotFound
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return Binding{}, err
	}
	if (j.Terminal == "succeeded" || j.Terminal == "outcome_unknown") && b.PauseState == "pausing" && b.PauseFenceRevision == fencedRevision {
		return b, nil
	}
	if (j.Terminal != "" && j.Terminal != "outcome_unknown") || b.PauseState != "fencing" || b.PauseCommandID != commandID ||
		b.PauseFenceExpectedRevision < 0 || fencedRevision != b.PauseFenceExpectedRevision+1 {
		return Binding{}, ErrPhase
	}
	b.PauseState = "pausing"
	b.PauseFenceRevision = fencedRevision
	b.Revision++
	b.ActiveCommandID = ""
	b.UpdatedAt = time.Now().UTC()
	now := b.UpdatedAt.Format(time.RFC3339Nano)
	projection, err := json.Marshal(b.Projection())
	if err != nil {
		return Binding{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE bindings SET pause_state='pausing',pause_fence_revision=?,revision=?,active_command_id=NULL,updated_at=? WHERE id=? AND pause_state='fencing' AND pause_command_id=?`, fencedRevision, b.Revision, now, b.ID, commandID)
	if err != nil {
		return Binding{}, err
	}
	if j.Terminal == "" {
		_, err = tx.ExecContext(ctx, `UPDATE journals SET terminal='succeeded',phase='terminal',result=?,resulting_revision=?,report_pending=1,updated_at=? WHERE command_id=? AND terminal=''`, projection, b.Revision, now, commandID)
		if err != nil {
			return Binding{}, err
		}
		if err = recordTerminalTx(ctx, tx, commandID, ""); err != nil {
			return Binding{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	if j.Terminal == "outcome_unknown" {
		return s.Get(ctx, b.ID)
	}
	if s.afterReceiptCommit != nil {
		s.afterReceiptCommit(commandID)
	}
	return b, nil
}

// ListPauseIntents includes unfinished fencing and background release. Its
// bounded page is enough for the one-room manager's periodic reconciliation.
func (s *Store) ListPauseIntents(ctx context.Context) ([]Binding, error) {
	rows, err := s.db.QueryContext(ctx, bindingSelect+` WHERE pause_state IN ('fencing','pausing','error') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// FinishPauseRelease only records a paused controller after its exact owned
// process and connector have been observed closed.
func (s *Store) FinishPauseRelease(ctx context.Context, bindingID string, expectedRevision int64) (Binding, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.db.ExecContext(ctx, `UPDATE bindings SET pause_state='paused',controller_state='none',turn_state='idle',attachment_state='unknown',revision=revision+1,last_released_at=?,updated_at=? WHERE id=? AND revision=? AND pause_state='pausing' AND active_command_id IS NULL`, now, now, bindingID, expectedRevision)
	if err != nil {
		return Binding{}, err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return Binding{}, ErrRevision
	}
	return s.Get(ctx, bindingID)
}

// MarkPauseError retains the core delivery fence. It does not assert that an
// uncertain native task completed or that a lost controller was safely idle.
func (s *Store) MarkPauseError(ctx context.Context, bindingID string, expectedRevision int64, code, summary string) (Binding, error) {
	if code == "" || summary == "" {
		return Binding{}, errors.New("pause failure evidence is required")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.db.ExecContext(ctx, `UPDATE bindings SET pause_state='error',availability_code='unknown',last_failure_at=?,last_failure_code=?,last_failure_summary=?,revision=revision+1,updated_at=? WHERE id=? AND revision=? AND pause_state IN ('fencing','pausing')`, now, code, summary, now, bindingID, expectedRevision)
	if err != nil {
		return Binding{}, err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return Binding{}, ErrRevision
	}
	return s.Get(ctx, bindingID)
}

// RetryPauseRelease continues an existing intent after its exact delivery
// fence has been confirmed again. Error diagnostics and command receipts are
// preserved; this is not an acquisition or an automatic resume.
func (s *Store) RetryPauseRelease(ctx context.Context, bindingID string, expectedRevision, fenceRevision int64) (Binding, error) {
	if fenceRevision < 1 {
		return Binding{}, ErrUnsafeState
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.db.ExecContext(ctx, `UPDATE bindings SET pause_state='pausing',revision=revision+1,updated_at=? WHERE id=? AND revision=? AND pause_state='error' AND active_command_id IS NULL AND pause_fence_revision=? AND pause_token IS NOT NULL`, now, bindingID, expectedRevision, fenceRevision)
	if err != nil {
		return Binding{}, err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return Binding{}, ErrRevision
	}
	return s.Get(ctx, bindingID)
}

// PauseJournal remains an ordinary service-command journal. A pre-fence
// failure is uncertain to the caller, while the durable intent remains for
// background reconciliation.
func (s *Store) MarkPauseCommandUnknown(ctx context.Context, commandID, code, summary string) (Binding, error) {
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
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return Binding{}, err
	}
	if b.PauseState != "fencing" || b.ActiveCommandID != commandID || j.Terminal != "" {
		return Binding{}, ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `UPDATE bindings SET active_command_id=NULL,revision=revision+1,last_failure_at=?,last_failure_code=?,last_failure_summary=?,updated_at=? WHERE id=? AND active_command_id=?`, now, code, summary, now, b.ID, commandID)
	if err != nil {
		return Binding{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE journals SET terminal='outcome_unknown',phase='terminal',failure_code=?,failure_summary=?,resulting_revision=?,updated_at=? WHERE command_id=? AND terminal=''`, code, summary, b.Revision+1, now, commandID)
	if err == nil {
		err = recordTerminalTx(ctx, tx, commandID, "")
	}
	if err != nil {
		return Binding{}, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, b.ID)
}

// FinalizeResume publishes a successful exact acquire only after the core
// confirms that the original Pause fence was released.
func (s *Store) FinalizeResume(ctx context.Context, commandID string) (Binding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	// A cut-off command makes no further ordinary progress.
	if err := requireUncutTx(ctx, tx, commandID); err != nil {
		return Binding{}, err
	}
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return Binding{}, err
	}
	if !found {
		return Binding{}, ErrNotFound
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return Binding{}, err
	}
	if j.Operation != "controller.acquire" || j.Terminal != "" || j.Phase != "resume_attached" || b.PauseState != "resuming" ||
		b.ControllerState != "ready" || b.AttachmentState != "online" || b.ActiveCommandID != "" {
		return Binding{}, ErrPhase
	}
	b.PauseState, b.PauseCommandID, b.PauseToken = "none", "", ""
	b.PauseFenceExpectedRevision, b.PauseFenceRevision = -1, 0
	if j.HasServiceContext {
		b.DesiredRunning = true
		b.DesiredSourceAcquisitionID = AcquisitionID(j)
		b.RecoveryAttemptConsumed = false
		b.ServiceID = j.ServiceID
		b.EnablementRevision = j.EnablementRevision
		b.IntentionalStopCount = j.IntentionalStopCount
	}
	b.Revision++
	b.ActiveCommandID = ""
	b.UpdatedAt = time.Now().UTC()
	now := b.UpdatedAt.Format(time.RFC3339Nano)
	result, err := json.Marshal(b.Projection())
	if err != nil {
		return Binding{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE bindings SET pause_state='none',pause_command_id=NULL,pause_token=NULL,pause_fence_expected_revision=-1,pause_fence_revision=0,desired_running=?,desired_source_acquisition_id=NULLIF(?,''),recovery_attempt_consumed=?,service_id=NULLIF(?,''),enablement_revision=?,intentional_stop_count=?,revision=?,updated_at=? WHERE id=? AND revision=? AND pause_state='resuming'`, b.DesiredRunning, b.DesiredSourceAcquisitionID, b.RecoveryAttemptConsumed, b.ServiceID, b.EnablementRevision, b.IntentionalStopCount, b.Revision, now, b.ID, b.Revision-1)
	if err != nil {
		return Binding{}, err
	}
	reportPending := j.Origin == JournalOriginCoreCommand
	_, err = tx.ExecContext(ctx, `UPDATE journals SET terminal='succeeded',phase='terminal',result=?,resulting_revision=?,report_pending=?,updated_at=? WHERE command_id=? AND terminal='' AND phase='resume_attached' AND report_pending=0`, result, b.Revision, reportPending, now, commandID)
	if err != nil {
		return Binding{}, err
	}
	if err = recordTerminalTx(ctx, tx, commandID, ""); err != nil {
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

// MarkResumeRecovered records core's atomic recovery barrier after an
// interrupted exact acquire. The worker remains unavailable, but the new
// token and revision preserve the durable fence evidence for inspection.
func (s *Store) MarkResumeRecovered(ctx context.Context, commandID, recoveryToken string, fenceRevision int64) (Binding, error) {
	if recoveryToken != ResumeRecoveryToken(commandID) || fenceRevision < 2 {
		return Binding{}, errors.New("invalid prepared resume recovery fence")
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
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return Binding{}, err
	}
	if j.Operation != "controller.acquire" || j.Terminal != "outcome_unknown" || j.Phase != "resume_attached" || b.PauseState != "resuming" ||
		(fenceRevision != b.PauseFenceRevision+1 && fenceRevision != b.PauseFenceRevision+2) {
		return Binding{}, ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	const code = "resume_recovery_fenced"
	const summary = "the prepared resume could not be finalized; an atomic recovery fence blocks new deliveries while the manager safely releases the exact controller"
	_, err = tx.ExecContext(ctx, `UPDATE bindings SET pause_state='error',pause_token=?,pause_fence_expected_revision=?,pause_fence_revision=?,availability_code='unknown',last_failure_at=?,last_failure_code=?,last_failure_summary=?,revision=revision+1,updated_at=? WHERE id=? AND revision=? AND pause_state='resuming'`, recoveryToken, fenceRevision-1, fenceRevision, now, code, summary, now, b.ID, b.Revision)
	if err != nil {
		return Binding{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE journals SET terminal='outcome_unknown',phase='terminal',result=NULL,report_pending=0,failure_code=?,failure_summary=?,resulting_revision=?,updated_at=? WHERE command_id=? AND terminal IN ('','outcome_unknown') AND phase='resume_attached' AND report_pending=0`, code, summary, b.Revision+1, now, commandID)
	if err != nil {
		return Binding{}, err
	}
	if err = recordTerminalTx(ctx, tx, commandID, ""); err != nil {
		return Binding{}, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, b.ID)
}

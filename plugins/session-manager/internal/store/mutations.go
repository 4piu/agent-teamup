package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

func (s *Store) Reserve(ctx context.Context, request MutationRequest) (Binding, Journal, bool, error) {
	if request.Origin == "" {
		request.Origin = JournalOriginCoreCommand
	}
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if request.Operation != "controller.acquire" && request.Operation != "controller.release" && request.Operation != "worker.configure" && request.Operation != "worker.clear" && request.Operation != "worker.compact" {
		return Binding{}, Journal{}, false, errors.New("unsupported mutation")
	}
	if request.Origin != JournalOriginCoreCommand && request.Origin != JournalOriginManagerRecovery {
		return Binding{}, Journal{}, false, errors.New("invalid journal origin")
	}
	if request.ServiceContext != nil && validateServiceContext(*request.ServiceContext) != nil {
		return Binding{}, Journal{}, false, errors.New("invalid service context")
	}
	if request.Origin == JournalOriginManagerRecovery {
		if request.Operation != "controller.acquire" || request.ServiceContext == nil || !validText(request.SourceAcquisitionID, 256) {
			return Binding{}, Journal{}, false, errors.New("automatic recovery requires an exact source and service context")
		}
	} else if request.SourceAcquisitionID != "" {
		return Binding{}, Journal{}, false, errors.New("source acquisition is valid only for automatic recovery")
	}
	if len(request.BindingID) > 128 || request.ExpectedRevision < 1 {
		return Binding{}, Journal{}, false, errors.New("invalid binding target")
	}
	if request.Operation == "worker.configure" {
		if request.TargetSettings == nil || validateRequestedSettings(*request.TargetSettings) != nil {
			return Binding{}, Journal{}, false, errors.New("valid configure target is required")
		}
	} else if request.TargetSettings != nil {
		return Binding{}, Journal{}, false, errors.New("settings target is valid only for configure")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	defer tx.Rollback()
	if j, found, err := getJournalTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	} else if found {
		if j.InputDigest != request.InputDigest || j.Operation != request.Operation || j.BindingID != request.BindingID || j.TargetRevision != request.ExpectedRevision || j.Origin != request.Origin || j.SourceAcquisitionID != request.SourceAcquisitionID {
			return Binding{}, j, false, ErrCommandConflict
		}
		b, e := getBindingTx(ctx, tx, j.BindingID)
		return b, j, true, e
	}
	b, err := getBindingTx(ctx, tx, request.BindingID)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if removalFenced(b) {
		return Binding{}, Journal{}, false, ErrWorkerRemoving
	}
	if b.Revision != request.ExpectedRevision {
		return Binding{}, Journal{}, false, ErrRevision
	}
	if b.ActiveCommandID != "" {
		return Binding{}, Journal{}, false, ErrReserved
	}
	if request.Origin == JournalOriginManagerRecovery {
		if err := recoveryEligibleTx(ctx, tx, b, request); err != nil {
			return Binding{}, Journal{}, false, err
		}
	}
	resuming := request.Operation == "controller.acquire" && b.PauseState == "paused"
	if b.PauseState != "none" && !resuming && !(request.Operation == "worker.clear" && b.PauseState == "paused") {
		return Binding{}, Journal{}, false, ErrUnsafeState
	}
	if request.Operation == "controller.release" && b.ControllerState == "none" && b.TurnState == "idle" {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		result, marshalErr := json.Marshal(b.Projection())
		if marshalErr != nil {
			return Binding{}, Journal{}, false, marshalErr
		}
		if _, err = tx.ExecContext(ctx, `UPDATE bindings SET desired_running=0,recovery_attempt_consumed=0 WHERE id=?`, b.ID); err != nil {
			return Binding{}, Journal{}, false, err
		}
		serviceID, enablementRevision, intentionalStopCount, hasContext := serviceContextValues(request.ServiceContext)
		_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,terminal,result,resulting_revision,report_pending,origin,source_acquisition_id,service_id,enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at,core_authority_epoch) VALUES(?,?,?,?,?,'terminal','succeeded',?,?,1,?,?,?,?,?,?,?,?,?)`, request.CommandID, request.InputDigest, request.Operation, b.ID, b.Revision, result, b.Revision, request.Origin, request.SourceAcquisitionID, serviceID, enablementRevision, intentionalStopCount, hasContext, now, now, coreAuthority(ctx))
		if err != nil {
			return Binding{}, Journal{}, false, err
		}
		if err = recordTerminalTx(ctx, tx, request.CommandID, ""); err != nil {
			return Binding{}, Journal{}, false, err
		}
		if err = tx.Commit(); err != nil {
			return Binding{}, Journal{}, false, err
		}
		j, _, _ := s.Journal(ctx, request.CommandID)
		return b, j, false, nil
	}
	checked := b
	if request.ReleaseIdleObserved && request.Operation == "controller.release" && b.LastFailure != nil && b.LastFailure.Code == "delivery_drain_incomplete" {
		checked.TurnState = "idle"
	}
	if err := safeFor(request.Operation, checked); err != nil {
		return Binding{}, Journal{}, false, err
	}
	controller := "starting"
	if request.Operation == "controller.release" {
		controller = "stopping"
	} else if request.Operation == "worker.configure" || request.Operation == "worker.clear" || request.Operation == "worker.compact" {
		controller = b.ControllerState
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	next := b.Revision + 1
	pauseState := b.PauseState
	if resuming {
		pauseState = "resuming"
	}
	desiredRunning := b.DesiredRunning
	recoveryConsumed := b.RecoveryAttemptConsumed
	if request.Operation == "controller.release" {
		desiredRunning, recoveryConsumed = false, false
	}
	if request.Origin == JournalOriginManagerRecovery {
		recoveryConsumed = true
	}
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=?,controller_state=?,pause_state=?,active_command_id=?,desired_running=?,recovery_attempt_consumed=?,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL`, next, controller, pauseState, request.CommandID, desiredRunning, recoveryConsumed, now, b.ID, b.Revision)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return Binding{}, Journal{}, false, ErrRevision
	}
	if request.Operation == "controller.acquire" && b.NativeLocator != "" {
		// Acquire and automatic recovery re-claim the binding's own
		// conversation; a disposition or another owner refuses it.
		if err := claimOwnershipTx(ctx, tx, b, b.NativeLocator); err != nil {
			return Binding{}, Journal{}, false, err
		}
	}
	serviceID, enablementRevision, intentionalStopCount, hasContext := serviceContextValues(request.ServiceContext)
	_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,origin,source_acquisition_id,service_id,enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at,core_authority_epoch) VALUES(?,?,?,?,?,'reserved',?,?,?,?,?,?,?,?,?)`, request.CommandID, request.InputDigest, request.Operation, b.ID, b.Revision, request.Origin, request.SourceAcquisitionID, serviceID, enablementRevision, intentionalStopCount, hasContext, now, now, coreAuthority(ctx))
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, Journal{}, false, err
	}
	nb, _ := s.Get(ctx, b.ID)
	j, _, _ := s.Journal(ctx, request.CommandID)
	return nb, j, false, nil
}

func safeFor(operation string, b Binding) error {
	if operation == "worker.clear" || operation == "worker.compact" {
		if b.ActiveCommandID != "" || b.BindingState != "managed" || b.MemberID == "" || b.TurnState != "idle" || (b.ControllerState != "ready" && b.ControllerState != "none") {
			return ErrUnsafeState
		}
	}
	if b.PauseState != "none" && !(operation == "controller.acquire" && b.PauseState == "paused") && !(operation == "worker.clear" && b.PauseState == "paused") {
		return ErrUnsafeState
	}
	if b.ConversationState == "unknown" || b.ControllerState == "unknown" || b.TurnState == "unknown" {
		return ErrUnsafeState
	}
	if operation == "controller.acquire" {
		if b.ControllerState == "ready" {
			return ErrAlreadyAcquired
		}
		if b.MemberID == "" || b.BindingState != "managed" || b.ControllerState != "none" || b.TurnState != "idle" || (b.ConversationState != "available" && b.ConversationState != "unavailable") {
			return ErrUnsafeState
		}
	}
	if operation == "controller.release" {
		if b.ControllerState != "ready" || b.TurnState != "idle" {
			return ErrUnsafeState
		}
	}
	if operation == "worker.configure" {
		if b.NativeLocator == "" || b.MemberID == "" || b.BindingState != "managed" || b.ConversationState != "available" || b.ControllerState != "ready" || (b.TurnState != "idle" && b.TurnState != "working") {
			return ErrUnsafeState
		}
	}
	return nil
}

func (s *Store) SetNativeIdentity(ctx context.Context, commandID, namespace, locator string) error {
	if !namespacePattern.MatchString(namespace) || !validText(locator, 4096) {
		return errors.New("native identity is required")
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	// A cut-off command makes no further ordinary progress; the conversation
	// it returned is still recorded, fenced, as a late native handle.
	if err := requireUncutTx(ctx, tx, commandID); err != nil {
		if errors.Is(err, ErrCutOff) {
			_ = tx.Rollback()
			if lateErr := s.RecordLateNativeHandle(ctx, commandID, locator); lateErr != nil {
				return errors.Join(err, lateErr)
			}
		}
		return err
	}
	j, found, e := getJournalTx(ctx, tx, commandID)
	if e != nil {
		return e
	}
	if !found {
		return ErrNotFound
	}
	if (j.Operation != "worker.spawn" && j.Operation != "worker.clear" && j.Operation != "controller.acquire") || j.Terminal != "" {
		return ErrPhase
	}
	b, e := getBindingTx(ctx, tx, j.BindingID)
	if e != nil {
		return e
	}
	if b.ActiveCommandID != commandID {
		return ErrReserved
	}
	if b.SubjectNamespace != namespace {
		return ErrIdentity
	}
	if b.NativeLocator != "" {
		if b.NativeLocator != locator || b.SubjectNamespace != namespace {
			return ErrIdentity
		}
		if j.Phase != "reserved" {
			return nil
		}
		return ErrPhase
	}
	if j.Phase != "thread_start_requested" {
		return ErrPhase
	}
	if j.Operation != "worker.spawn" {
		var used bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cleared_conversations WHERE binding_id=? AND native_locator=?)`, b.ID, locator).Scan(&used); err != nil {
			return err
		}
		if used {
			return ErrIdentity
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, e := tx.ExecContext(ctx, `UPDATE bindings SET native_locator=?,revision=revision+1,updated_at=? WHERE id=? AND active_command_id=? AND native_locator IS NULL`, locator, now, b.ID, commandID)
	if isUnique(e) {
		return ErrIdentity
	}
	if e != nil {
		return e
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	// The exact returned conversation is claimed with its locator, before
	// any further managed effect.
	if e = claimOwnershipTx(ctx, tx, b, locator); e != nil {
		return e
	}
	result, e = tx.ExecContext(ctx, `UPDATE journals SET phase='native_identity_recorded',resulting_revision=?,updated_at=? WHERE command_id=? AND phase='thread_start_requested' AND terminal=''`, b.Revision+1, now, commandID)
	if e != nil {
		return e
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	return tx.Commit()
}

func (s *Store) Advance(ctx context.Context, commandID, expectedPhase, nextPhase string) error {
	if expectedPhase == "" || nextPhase == "" || expectedPhase == nextPhase || len(expectedPhase) > 64 || len(nextPhase) > 64 {
		return errors.New("phase required")
	}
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
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	if j.Terminal != "" || b.ActiveCommandID != commandID {
		return ErrReserved
	}
	if j.Phase != expectedPhase {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE journals SET phase=?,resulting_revision=?,updated_at=? WHERE command_id=? AND phase=? AND terminal=''`, nextPhase, b.Revision+1, now, commandID, expectedPhase)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	result, err = tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,updated_at=? WHERE id=? AND active_command_id=? AND revision=?`, now, b.ID, commandID, b.Revision)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrReserved
	}
	return tx.Commit()
}

// RecordCorrelation durably records the unique native request correlation
// before the associated effect may be submitted. Replaying the same key is a
// no-op; replacing it would make crash reconciliation ambiguous and fails.
func (s *Store) RecordCorrelation(ctx context.Context, commandID, expectedPhase, nextPhase, key string) error {
	if expectedPhase == "" || nextPhase == "" || expectedPhase == nextPhase || !validText(key, 256) {
		return errors.New("valid phases and correlation key are required")
	}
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
	if j.Operation != "worker.spawn" && j.Operation != "worker.enroll" && j.Operation != "controller.acquire" && j.Operation != "worker.clear" {
		return ErrPhase
	}
	if j.Terminal != "" {
		return ErrReserved
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	if b.ActiveCommandID != commandID {
		return ErrReserved
	}
	if j.CorrelationKey != "" {
		if j.CorrelationKey == key {
			return nil
		}
		return ErrCommandConflict
	}
	if j.Phase != expectedPhase {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE journals SET phase=?,correlation_key=?,resulting_revision=?,updated_at=? WHERE command_id=? AND phase=? AND correlation_key IS NULL AND terminal=''`, nextPhase, key, b.Revision+1, now, commandID, expectedPhase)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	result, err = tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,updated_at=? WHERE id=? AND active_command_id=? AND revision=?`, now, b.ID, commandID, b.Revision)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrReserved
	}
	return tx.Commit()
}

// RecordMemberEvidence persists the exact connector correlation as soon as it
// is observed, before later native durability checks. This gives restart
// reconciliation the stable member needed to prove a completed partial spawn
// or enrollment.
func (s *Store) RecordMemberEvidence(ctx context.Context, commandID, memberID string) error {
	if !validText(memberID, 132) {
		return errors.New("valid member ID is required")
	}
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
	if (j.Operation != "worker.spawn" && j.Operation != "worker.enroll") || j.Terminal != "" {
		return ErrPhase
	}
	binding, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	if binding.ActiveCommandID != commandID {
		return ErrReserved
	}
	if binding.MemberID != "" {
		if binding.MemberID == memberID && j.Phase == "attachment_observed" {
			return nil
		}
		if binding.MemberID != memberID || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" {
			return ErrIdentity
		}
	}
	if j.Phase != "onboarding_requested" {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET member_id=?,revision=revision+1,attachment_state='online',updated_at=? WHERE id=? AND revision=? AND active_command_id=? AND (member_id IS NULL OR member_id=?)`, memberID, now, binding.ID, binding.Revision, commandID, memberID)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	result, err = tx.ExecContext(ctx, `UPDATE journals SET phase='attachment_observed',resulting_revision=?,updated_at=? WHERE command_id=? AND phase='onboarding_requested' AND terminal=''`, binding.Revision+1, now, commandID)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	return tx.Commit()
}

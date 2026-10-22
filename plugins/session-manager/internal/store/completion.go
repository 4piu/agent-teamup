package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

func (s *Store) Complete(ctx context.Context, commandID, terminal string, patch Patch) (Binding, error) {
	if terminal != "succeeded" && terminal != "failed" && terminal != "outcome_unknown" {
		return Binding{}, errors.New("invalid terminal")
	}
	if err := validatePatch(patch); err != nil {
		return Binding{}, err
	}
	if patch.NativeLocator != nil {
		return Binding{}, ErrIdentity
	}
	if terminal != "succeeded" {
		if patch.FailureCode == "" {
			patch.FailureCode = terminal
		}
		if patch.FailureSummary == "" {
			patch.FailureSummary = "manager operation did not establish success"
		}
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return Binding{}, e
	}
	defer tx.Rollback()
	j, found, e := getJournalTx(ctx, tx, commandID)
	if e != nil {
		return Binding{}, e
	}
	if !found {
		return Binding{}, ErrNotFound
	}
	b, e := getBindingTx(ctx, tx, j.BindingID)
	if e != nil {
		return Binding{}, e
	}
	if j.Terminal != "" {
		if j.Terminal == terminal && j.FailureCode == patch.FailureCode && j.FailureSummary == patch.FailureSummary && jsonEquivalent(j.Result, patch.Result) && patchMatchesBinding(patch, b) {
			return b, nil
		}
		return Binding{}, ErrCommandConflict
	}
	// After a cutoff a new success is refused (an exact replay of one already
	// committed is answered above); a failure or unknown outcome is still
	// recorded, so the command's captured creator can settle.
	if terminal == "succeeded" {
		if err := requireUncutTx(ctx, tx, commandID); err != nil {
			return Binding{}, err
		}
	}
	if patch.RecoveredControllerAbsent && (terminal != "succeeded" || (j.Operation != "worker.spawn" && j.Operation != "worker.enroll")) {
		return Binding{}, errors.New("recovered controller absence is valid only for successful worker-creation reconciliation")
	}
	if patch.ConfigureControllerAbsent && (terminal != "outcome_unknown" || j.Operation != "worker.configure") {
		return Binding{}, errors.New("configure controller absence is valid only for uncertain configure")
	}
	if patch.ClearEffectiveSettings && (terminal != "outcome_unknown" || j.Operation != "worker.configure") {
		return Binding{}, errors.New("effective settings may be cleared only for uncertain configure")
	}
	if patch.ClearNativeLocator && (terminal != "failed" || j.Operation != "worker.enroll" || b.MemberID != "" || j.CorrelationKey != "" || (j.Phase != "reserved" && j.Phase != "resume_requested")) {
		return Binding{}, errors.New("native identity may be released only after definite pre-effect enrollment failure")
	}
	if b.ActiveCommandID != commandID {
		return Binding{}, ErrReserved
	}
	if failure := patch.ClearRestartFailure; failure != nil && (terminal != "succeeded" || j.Operation != "worker.clear" || b.ControllerState != "starting" || failure.Code == "" || failure.Detail == "" || patch.FailureCode != "" || patch.FailureSummary != "") {
		return Binding{}, ErrUnsafeState
	}
	if patch.ClearNativeLocator {
		// The conversation was never taken, so the claim this enrollment made
		// on it ends with the locator; a later explicit enrollment can adopt it.
		if e = releaseUnlaunchedOwnershipTx(ctx, tx, b, b.NativeLocator); e != nil {
			return Binding{}, e
		}
	}
	if patch.MemberID != nil && (*patch.MemberID == "" || (b.MemberID != "" && b.MemberID != *patch.MemberID)) {
		return Binding{}, ErrIdentity
	}
	if terminal == "succeeded" {
		if err := validateSuccessPatch(j.Operation, patch); err != nil {
			return Binding{}, err
		}
	}
	if patch.ClearRestartFailure != nil && b.NativeLocator != "" && !restartConversationClaimed(b, j) {
		// A temporary native conversation whose ownership was not claimed is
		// not a resume target. Retire it atomically with the cleared receipt.
		// After a successful claim the real authoritative ID stays pinned, so
		// Resume recovers it rather than requesting another replacement.
		if _, e = tx.ExecContext(ctx, `INSERT INTO cleared_conversations(binding_id,native_locator) VALUES(?,?)`, b.ID, b.NativeLocator); e != nil {
			return Binding{}, e
		}
	}
	fenced, fencedState := removalFenced(b), b.BindingState
	transition, transitionErr := completeTransition(b, j, terminal, patch)
	if transitionErr != nil {
		return Binding{}, transitionErr
	}
	b = transition.binding
	if fenced {
		// The operation's own outcome is recorded unchanged; removal keeps the
		// binding out of managed and out of automatic recovery.
		b.BindingState, b.DesiredRunning, b.DesiredSourceAcquisitionID = fencedState, false, ""
	}
	b.Revision++
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	lastAcquired, lastReleased, lastOnline := nullableTime(b.LastAcquiredAt), nullableTime(b.LastReleasedAt), nullableTime(b.LastOnlineAt)
	if terminal == "succeeded" && (j.Operation == "worker.spawn" || j.Operation == "worker.enroll" || j.Operation == "controller.acquire") {
		lastAcquired = now
		lastOnline = now
		b.LastAcquiredAt = &nowTime
		b.LastOnlineAt = &nowTime
	}
	if terminal == "succeeded" && j.Operation == "controller.release" {
		lastReleased = now
		b.LastReleasedAt = &nowTime
	}
	lastFailure, failureCode, failureSummary := nullableTime(b.LastFailureAt), nullableString(b.LastFailure), nullableFailureSummary(b.LastFailure)
	if terminal != "succeeded" {
		lastFailure = now
		failureCode = patch.FailureCode
		failureSummary = patch.FailureSummary
		b.LastFailureAt = &nowTime
		b.LastFailure = &Failure{Code: patch.FailureCode, Summary: patch.FailureSummary, ObservedAt: now}
	}
	if failure := patch.ClearRestartFailure; failure != nil {
		lastFailure, failureCode, failureSummary = now, failure.Code, failure.Detail
		b.LastFailureAt = &nowTime
		b.LastFailure = &Failure{Code: failure.Code, Summary: failure.Detail, ObservedAt: now}
	}
	effectiveObservedAt := nullableSetting(b.EffectiveSettings.ObservedAt)
	b.UpdatedAt = nowTime
	availabilityObservedAt := now
	configurePreservesAvailability := j.Operation == "worker.configure" && terminal != "outcome_unknown" &&
		patch.AvailabilityCode == nil && patch.AvailabilityRetryAt == nil && patch.AvailabilitySummary == nil
	if configurePreservesAvailability {
		availabilityObservedAt = nullableTime(b.AvailabilityObservedAt)
	} else {
		b.AvailabilityObservedAt = &nowTime
	}
	if terminal == "succeeded" && len(patch.Result) == 0 {
		var result any = b.Projection()
		if patch.ClearRestartFailure != nil {
			result = ClearResult{PublicBinding: b.Projection(), Cleared: true, RestartFailure: patch.ClearRestartFailure}
		}
		patch.Result, e = json.Marshal(result)
		if e != nil {
			return Binding{}, e
		}
	}
	result, e := tx.ExecContext(ctx, `UPDATE bindings SET native_locator=NULLIF(?,''),member_id=NULLIF(?,''),revision=?,binding_state=?,conversation_state=?,controller_state=?,turn_state=?,attachment_state=?,pause_state=?,availability_code=?,availability_observed_at=NULLIF(?,''),availability_retry_at=NULLIF(?,''),availability_summary=NULLIF(?,''),requested_model=NULLIF(?,''),requested_reasoning_effort=NULLIF(?,''),requested_sandbox=NULLIF(?,''),requested_account_context=NULLIF(?,''),effective_model=NULLIF(?,''),effective_reasoning_effort=NULLIF(?,''),effective_sandbox=NULLIF(?,''),effective_account_context=NULLIF(?,''),effective_settings_observed_at=NULLIF(?,''),active_command_id=NULL,desired_running=?,desired_source_acquisition_id=NULLIF(?,''),recovery_attempt_consumed=?,service_id=NULLIF(?,''),enablement_revision=?,intentional_stop_count=?,updated_at=?,last_acquired_at=NULLIF(?,''),last_released_at=NULLIF(?,''),last_online_at=NULLIF(?,''),last_failure_at=NULLIF(?,''),last_failure_code=NULLIF(?,''),last_failure_summary=NULLIF(?,'') WHERE id=? AND active_command_id=?`, b.NativeLocator, b.MemberID, b.Revision, b.BindingState, b.ConversationState, b.ControllerState, b.TurnState, b.AttachmentState, b.PauseState, b.AvailabilityCode, availabilityObservedAt, nullableTime(b.AvailabilityRetryAt), b.AvailabilitySummary, nullableSetting(b.RequestedSettings.Model), nullableSetting(b.RequestedSettings.ReasoningEffort), nullableSetting(b.RequestedSettings.Sandbox), nullableSetting(b.RequestedSettings.AccountContext), nullableSetting(b.EffectiveSettings.Model), nullableSetting(b.EffectiveSettings.ReasoningEffort), nullableSetting(b.EffectiveSettings.Sandbox), nullableSetting(b.EffectiveSettings.AccountContext), effectiveObservedAt, b.DesiredRunning, b.DesiredSourceAcquisitionID, b.RecoveryAttemptConsumed, b.ServiceID, b.EnablementRevision, b.IntentionalStopCount, now, lastAcquired, lastReleased, lastOnline, lastFailure, failureCode, failureSummary, b.ID, commandID)
	if isUnique(e) {
		return Binding{}, ErrIdentity
	}
	if e != nil {
		return Binding{}, e
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, ErrReserved
	}
	reportPending, journalTerminal, journalPhase := transition.reportPending, transition.journalTerminal, transition.journalPhase
	_, e = tx.ExecContext(ctx, `UPDATE journals SET terminal=?,phase=?,result=?,failure_code=?,failure_summary=?,resulting_revision=?,report_pending=?,updated_at=? WHERE command_id=?`, journalTerminal, journalPhase, nullableBytes(patch.Result), patch.FailureCode, patch.FailureSummary, b.Revision, reportPending, now, commandID)
	if e != nil {
		return Binding{}, e
	}
	if e = recordTerminalTx(ctx, tx, commandID, j.Phase); e != nil {
		return Binding{}, e
	}
	if e = tx.Commit(); e != nil {
		return Binding{}, e
	}
	b.ActiveCommandID = ""
	return b, nil
}

func applyPatch(b *Binding, p Patch) {
	if p.ClearNativeLocator {
		b.NativeLocator = ""
	}
	if p.BindingState != nil {
		b.BindingState = *p.BindingState
	}
	if p.ConversationState != nil {
		b.ConversationState = *p.ConversationState
	}
	if p.ControllerState != nil {
		b.ControllerState = *p.ControllerState
	}
	if p.TurnState != nil {
		b.TurnState = *p.TurnState
	}
	if p.AttachmentState != nil {
		b.AttachmentState = *p.AttachmentState
	}
	if p.AvailabilityCode != nil {
		b.AvailabilityCode = *p.AvailabilityCode
	}
	if p.MemberID != nil {
		b.MemberID = *p.MemberID
	}
	if p.RequestedSettings != nil {
		b.RequestedSettings = *p.RequestedSettings
	}
	if p.EffectiveSettings != nil {
		b.EffectiveSettings = *p.EffectiveSettings
	}
	if p.ClearEffectiveSettings {
		b.EffectiveSettings = Settings{}
	}
	if p.AvailabilityRetryAt != nil {
		b.AvailabilityRetryAt = parseOptionalTime(*p.AvailabilityRetryAt)
	}
	if p.AvailabilitySummary != nil {
		b.AvailabilitySummary = *p.AvailabilitySummary
	}
}

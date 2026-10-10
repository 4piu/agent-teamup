package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

func (s *Store) Get(ctx context.Context, id string) (Binding, error) {
	return scanBinding(s.db.QueryRowContext(ctx, bindingSelect+` WHERE id=?`, id))
}

func (s *Store) GetByOrigin(ctx context.Context, commandID string) (Binding, error) {
	return scanBinding(s.db.QueryRowContext(ctx, bindingSelect+` WHERE origin_command_id=?`, commandID))
}

func (s *Store) Journal(ctx context.Context, id string) (Journal, bool, error) {
	row := s.db.QueryRowContext(ctx, journalSelect+` WHERE command_id=?`, id)
	j, e := scanJournal(row)
	if errors.Is(e, sql.ErrNoRows) {
		return Journal{}, false, nil
	}
	return j, e == nil, e
}

func (s *Store) ListIncompleteJournals(ctx context.Context, limit int) ([]Journal, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("incomplete journal limit outside 1..1000")
	}
	rows, err := s.db.QueryContext(ctx, journalSelect+` WHERE terminal='' ORDER BY created_at,command_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Journal, 0)
	for rows.Next() {
		journal, scanErr := scanJournal(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, journal)
	}
	return result, rows.Err()
}

// ListPendingReports returns only locally proven terminal command outcomes
// whose acknowledgement by Teamup has not yet been recorded. Uncertain local
// outcomes are deliberately ineligible for late proof.
func (s *Store) ListPendingReports(ctx context.Context, limit int) ([]Journal, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("pending report limit outside 1..1000")
	}
	rows, err := s.db.QueryContext(ctx, journalSelect+` WHERE origin='core_command' AND report_pending=1 AND terminal IN ('succeeded','failed') ORDER BY created_at,command_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Journal, 0)
	for rows.Next() {
		journal, scanErr := scanJournal(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, journal)
	}
	return result, rows.Err()
}

// MarkReportSettled durably records that Teamup accepted the exact result.
// Commands without an eligible journal (including queries and uncertain
// outcomes) are intentional no-ops.
func (s *Store) MarkReportSettled(ctx context.Context, commandID string) error {
	if !commandIDPattern.MatchString(commandID) {
		return errors.New("invalid command ID")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE journals SET report_pending=0 WHERE command_id=? AND report_pending=1 AND terminal IN ('succeeded','failed')`, commandID)
	return err
}

func (s *Store) List(ctx context.Context, after string, limit int) ([]Binding, string, error) {
	if limit <= 0 || limit > 100 {
		return nil, "", errors.New("limit outside 1..100")
	}
	rows, e := s.db.QueryContext(ctx, bindingSelect+` WHERE id>? ORDER BY id LIMIT ?`, after, limit+1)
	if e != nil {
		return nil, "", e
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		b, e := scanBinding(rows)
		if e != nil {
			return nil, "", e
		}
		out = append(out, b)
	}
	next := ""
	if len(out) > limit {
		next = out[limit-1].ID
		out = out[:limit]
	}
	return out, next, rows.Err()
}

const bindingSelect = `SELECT id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,COALESCE(native_locator,''),COALESCE(member_id,''),profile_snapshot,revision,binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,COALESCE(requested_model,''),COALESCE(requested_reasoning_effort,''),COALESCE(requested_sandbox,''),COALESCE(requested_account_context,''),COALESCE(effective_model,''),COALESCE(effective_reasoning_effort,''),COALESCE(effective_sandbox,''),COALESCE(effective_account_context,''),COALESCE(effective_settings_observed_at,''),COALESCE(availability_retry_at,''),COALESCE(availability_summary,''),COALESCE(active_command_id,''),created_at,updated_at,COALESCE(availability_observed_at,''),COALESCE(last_acquired_at,''),COALESCE(last_released_at,''),COALESCE(last_online_at,''),COALESCE(last_failure_at,''),COALESCE(last_failure_code,''),COALESCE(last_failure_summary,''),pause_state,COALESCE(pause_command_id,''),COALESCE(pause_token,''),pause_fence_expected_revision,pause_fence_revision,COALESCE(control_owner,''),COALESCE(pending_control_claim,''),COALESCE(pending_owner_release,''),desired_running,COALESCE(desired_source_acquisition_id,''),recovery_attempt_consumed,COALESCE(service_id,''),enablement_revision,intentional_stop_count FROM bindings`

const journalSelect = `SELECT command_id,input_digest,operation,binding_id,target_revision,phase,COALESCE(correlation_key,''),terminal,COALESCE(result,''),failure_code,failure_summary,resulting_revision,report_pending,origin,COALESCE(source_acquisition_id,''),COALESCE(service_id,''),enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at FROM journals`

type scanner interface{ Scan(...any) error }

func scanBinding(r scanner) (Binding, error) {
	var b Binding
	var c, u, availability, retryAt, availabilitySummary, acquired, released, online, failureAt, failureCode, failureSummary string
	var requestedModel, requestedEffort, requestedSandbox, requestedAccount string
	var effectiveModel, effectiveEffort, effectiveSandbox, effectiveAccount, effectiveObservedAt string
	var ownerRaw, claimRaw, releaseRaw []byte
	e := r.Scan(&b.ID, &b.OriginCommandID, &b.ProfileID, &b.AdapterID, &b.AdapterVersion, &b.SubjectNamespace, &b.NativeLocator, &b.MemberID, &b.ProfileSnapshot, &b.Revision, &b.BindingState, &b.ConversationState, &b.ControllerState, &b.TurnState, &b.AttachmentState, &b.AvailabilityCode, &requestedModel, &requestedEffort, &requestedSandbox, &requestedAccount, &effectiveModel, &effectiveEffort, &effectiveSandbox, &effectiveAccount, &effectiveObservedAt, &retryAt, &availabilitySummary, &b.ActiveCommandID, &c, &u, &availability, &acquired, &released, &online, &failureAt, &failureCode, &failureSummary, &b.PauseState, &b.PauseCommandID, &b.PauseToken, &b.PauseFenceExpectedRevision, &b.PauseFenceRevision, &ownerRaw, &claimRaw, &releaseRaw, &b.DesiredRunning, &b.DesiredSourceAcquisitionID, &b.RecoveryAttemptConsumed, &b.ServiceID, &b.EnablementRevision, &b.IntentionalStopCount)
	if errors.Is(e, sql.ErrNoRows) {
		return b, ErrNotFound
	}
	if e == nil {
		if len(ownerRaw) != 0 {
			if err := json.Unmarshal(ownerRaw, &b.ControlOwner); err != nil {
				return b, err
			}
		}
		if len(claimRaw) != 0 {
			if err := json.Unmarshal(claimRaw, &b.PendingControlClaim); err != nil {
				return b, err
			}
		}
		if len(releaseRaw) != 0 {
			if err := json.Unmarshal(releaseRaw, &b.PendingOwnerRelease); err != nil {
				return b, err
			}
		}
		b.CreatedAt, _ = time.Parse(time.RFC3339Nano, c)
		b.UpdatedAt, _ = time.Parse(time.RFC3339Nano, u)
		b.AvailabilityObservedAt = parseOptionalTime(availability)
		b.AvailabilityRetryAt = parseOptionalTime(retryAt)
		b.AvailabilitySummary = availabilitySummary
		b.RequestedSettings = Settings{Model: stringPointer(requestedModel), ReasoningEffort: stringPointer(requestedEffort), Sandbox: stringPointer(requestedSandbox), AccountContext: stringPointer(requestedAccount)}
		b.EffectiveSettings = Settings{Model: stringPointer(effectiveModel), ReasoningEffort: stringPointer(effectiveEffort), Sandbox: stringPointer(effectiveSandbox), AccountContext: stringPointer(effectiveAccount), ObservedAt: stringPointer(effectiveObservedAt)}
		b.LastAcquiredAt = parseOptionalTime(acquired)
		b.LastReleasedAt = parseOptionalTime(released)
		b.LastOnlineAt = parseOptionalTime(online)
		b.LastFailureAt = parseOptionalTime(failureAt)
		if failureCode != "" {
			b.LastFailure = &Failure{Code: failureCode, Summary: failureSummary, ObservedAt: failureAt}
		}
	}
	return b, e
}

func scanJournal(r scanner) (Journal, error) {
	var j Journal
	var c, u string
	var result []byte
	e := r.Scan(&j.CommandID, &j.InputDigest, &j.Operation, &j.BindingID, &j.TargetRevision, &j.Phase, &j.CorrelationKey, &j.Terminal, &result, &j.FailureCode, &j.FailureSummary, &j.ResultingRevision, &j.ReportPending, &j.Origin, &j.SourceAcquisitionID, &j.ServiceID, &j.EnablementRevision, &j.IntentionalStopCount, &j.HasServiceContext, &c, &u)
	if e == nil {
		j.Result = append(json.RawMessage(nil), result...)
		j.CreatedAt, _ = time.Parse(time.RFC3339Nano, c)
		j.UpdatedAt, _ = time.Parse(time.RFC3339Nano, u)
	}
	return j, e
}

func getBindingTx(ctx context.Context, tx *sql.Tx, id string) (Binding, error) {
	return scanBinding(tx.QueryRowContext(ctx, bindingSelect+` WHERE id=?`, id))
}

func getJournalTx(ctx context.Context, tx *sql.Tx, id string) (Journal, bool, error) {
	j, e := scanJournal(tx.QueryRowContext(ctx, journalSelect+` WHERE command_id=?`, id))
	if errors.Is(e, sql.ErrNoRows) {
		return Journal{}, false, nil
	}
	return j, e == nil, e
}

func isUnique(err error) bool {
	return err != nil && regexp.MustCompile(`(?i)unique constraint`).MatchString(err.Error())
}

func nullableBytes(v []byte) any {
	if len(v) == 0 {
		return nil
	}
	return v
}

func parseOptionalTime(v string) *time.Time {
	if v == "" {
		return nil
	}
	parsed, e := time.Parse(time.RFC3339Nano, v)
	if e != nil {
		return nil
	}
	return &parsed
}

func nullableTime(v *time.Time) string {
	if v == nil {
		return ""
	}
	return v.Format(time.RFC3339Nano)
}

func nullableSetting(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func nullableString(v *Failure) string {
	if v == nil {
		return ""
	}
	return v.Code
}

func nullableFailureSummary(v *Failure) string {
	if v == nil {
		return ""
	}
	return v.Summary
}

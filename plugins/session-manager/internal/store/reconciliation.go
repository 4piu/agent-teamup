package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// P3b B5: an ordinary command's terminal owes a durable report tuple, and an
// outcome_unknown terminal owes a reconciliation record holding the exact
// target captured at that moment. Observation never redispatches; a proof
// is the manager's evidence beside the immutable terminal receipt, applied
// only while the command is uncut.

// Reconciliation states and classifications, as in schema v14.
const (
	ReconcilePending    = "pending"
	ReconcileBlocked    = "blocked"
	ReconcileResolved   = "resolved"
	ReconcileSuperseded = "superseded"

	ProvedSuccess    = "proved_success"
	ProvedFailure    = "proved_failure"
	DefiniteNoEffect = "definite_no_effect"
	Unresolved       = "unresolved"
)

// Capability reasons of a blocked record.
const (
	ReasonObservationUnsupported = "native_observation_unsupported"
	ReasonLocatorUnknown         = "native_locator_unknown"
	ReasonStoreUnknown           = "native_store_scope_unknown"
)

// ReconciliationTarget is what a terminal captured for later observation.
// Unknown fields stay empty and are never filled in from a later binding.
type ReconciliationTarget struct {
	Operation         string          `json:"operation"`
	Phase             string          `json:"phase"`
	BindingID         string          `json:"binding_id"`
	AdapterID         string          `json:"adapter_id"`
	AdapterVersion    string          `json:"adapter_version"`
	SubjectNamespace  string          `json:"subject_namespace"`
	NativeLocator     string          `json:"native_locator,omitempty"`
	NativeStore       string          `json:"native_store,omitempty"`
	CorrelationKey    string          `json:"correlation_key,omitempty"`
	MemberID          string          `json:"member_id,omitempty"`
	ProfileSnapshot   json.RawMessage `json:"profile_snapshot"`
	RequestedSettings *Settings       `json:"requested_settings,omitempty"`
}

// Reconciliation is one uncertain command's observation record.
type Reconciliation struct {
	CommandID, Route, State, Reason, Classification string
	Target                                          ReconciliationTarget
	Attempts                                        int
	NextAttemptAt                                   time.Time
	Evidence                                        json.RawMessage
}

// reconciliationPlan decides, from the route inventory, whether a terminal
// can be observed later and what its target is. Only exact native reads are
// observable; every other route is blocked with a named reason.
func reconciliationPlan(j Journal, b Binding) (state, reason string, target ReconciliationTarget) {
	target = ReconciliationTarget{Operation: j.Operation, Phase: j.Phase, BindingID: b.ID, AdapterID: b.AdapterID,
		AdapterVersion: b.AdapterVersion, SubjectNamespace: b.SubjectNamespace, NativeLocator: b.NativeLocator,
		CorrelationKey: j.CorrelationKey, MemberID: b.MemberID, ProfileSnapshot: b.ProfileSnapshot}
	var captured struct {
		NativeStore string `json:"native_store"`
	}
	_ = json.Unmarshal(b.ProfileSnapshot, &captured)
	target.NativeStore = captured.NativeStore
	codexStoreKnown := b.AdapterID != "codex-app-server" || captured.NativeStore != ""
	switch {
	case !codexStoreKnown && j.Operation != "controller.pause" && !(j.Operation == "controller.acquire" && j.Phase == "resume_attached"):
		// A Codex read is meaningful only in the exact store the binding was
		// created against; without it, nothing can be observed.
		return ReconcileBlocked, ReasonStoreUnknown, target
	case j.Operation == "controller.pause" || (j.Operation == "controller.acquire" && j.Phase == "resume_attached"):
		// Core-fence uncertainty has its own reconciler; the record keeps the
		// recorded failure as unresolved evidence.
		return ReconcileResolved, "", target
	case b.AdapterID == "codex-app-server" && (j.Operation == "worker.spawn" || j.Operation == "worker.enroll"):
		if b.NativeLocator == "" {
			return ReconcileBlocked, ReasonLocatorUnknown, target
		}
		if j.CorrelationKey == "" || b.MemberID == "" || (j.Phase != "onboarding_requested" && j.Phase != "attachment_observed") {
			return ReconcileBlocked, ReasonObservationUnsupported, target
		}
		return ReconcilePending, "", target
	case (b.AdapterID == "codex-app-server" || b.AdapterID == "opencode-service") && j.Operation == "worker.configure" && j.Phase == "settings_update_requested":
		if b.NativeLocator == "" {
			return ReconcileBlocked, ReasonLocatorUnknown, target
		}
		requested := b.RequestedSettings
		target.RequestedSettings = &requested
		return ReconcilePending, "", target
	case b.AdapterID == "codex-app-server" && j.Operation == "controller.stop-task" && j.Phase == "interrupt_requested":
		if b.NativeLocator == "" || j.CorrelationKey == "" {
			return ReconcileBlocked, ReasonLocatorUnknown, target
		}
		return ReconcilePending, "", target
	}
	return ReconcileBlocked, ReasonObservationUnsupported, target
}

// recordTerminalTx records what a terminal just written owes, in the
// terminal's own transaction: the ordinary report tuple of a core command
// and, for outcome_unknown, its reconciliation record. effectPhase is the
// journal's phase before the terminal moved it, which decides what can be
// observed. A cut-off command gets no record: its cleanup obligation owns
// its effects. Repeats are unchanged, so the first terminal's tuple is the
// one ever sent.
func recordTerminalTx(ctx context.Context, tx *sql.Tx, commandID, effectPhase string) error {
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil || !found || j.Terminal == "" {
		return err
	}
	if j.Origin == JournalOriginManagerRecovery {
		return recordRecoveryTerminalTx(ctx, tx, j)
	}
	if j.Origin != "core_command" {
		return nil
	}
	if effectPhase != "" {
		j.Phase = effectPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	body, err := json.Marshal(ReportBody{Terminal: j.Terminal, Code: j.FailureCode, Summary: j.FailureSummary, Result: rawOrNil(j.Result)})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO operation_reports(report_key,command_id,kind,effect_epoch,body_json,next_attempt_at,created_at)
 VALUES(?,?,'ordinary',(SELECT core_authority_epoch FROM journals WHERE command_id=?),?,?,?)`,
		OrdinaryReportKey(commandID), commandID, commandID, string(body), now, now); err != nil {
		return err
	}
	if j.Terminal != "outcome_unknown" {
		return nil
	}
	if err := requireUncutTx(ctx, tx, commandID); errors.Is(err, ErrCutOff) {
		return nil
	} else if err != nil {
		return err
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	state, reason, target := reconciliationPlan(j, b)
	encoded, err := json.Marshal(target)
	if err != nil {
		return err
	}
	var classification, evidence, next any
	switch state {
	case ReconcileResolved:
		classification = Unresolved
		recorded, err := json.Marshal(map[string]string{"failure_code": j.FailureCode, "failure_summary": j.FailureSummary})
		if err != nil {
			return err
		}
		evidence = string(recorded)
	case ReconcilePending:
		next = now
	}
	_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO operation_reconciliations(command_id,route,target_json,state,reason,next_attempt_at,classification,evidence_json,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?)`, commandID, b.AdapterID, string(encoded), state, nullableText(reason), next, classification, evidence, now, now)
	return err
}

func rawOrNil(value []byte) json.RawMessage {
	if len(value) == 0 {
		return nil
	}
	return json.RawMessage(value)
}

func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// supersedeReconciliationsTx ends the open records of commands a control
// captured: their cleanup obligation owns them now.
func supersedeReconciliationsTx(ctx context.Context, tx *sql.Tx, commandIDs []string, now string) error {
	for _, commandID := range commandIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE operation_reconciliations SET state='superseded',next_attempt_at=NULL,updated_at=?
 WHERE command_id=? AND state IN ('pending','blocked')`, now, commandID); err != nil {
			return err
		}
	}
	return nil
}

const reconciliationSelect = `SELECT command_id,route,target_json,state,COALESCE(reason,''),attempts,next_attempt_at,COALESCE(classification,''),evidence_json FROM operation_reconciliations`

func scanReconciliation(row interface{ Scan(...any) error }) (Reconciliation, error) {
	var r Reconciliation
	var target string
	var next, evidence sql.NullString
	if err := row.Scan(&r.CommandID, &r.Route, &target, &r.State, &r.Reason, &r.Attempts, &next, &r.Classification, &evidence); err != nil {
		return Reconciliation{}, err
	}
	if err := json.Unmarshal([]byte(target), &r.Target); err != nil {
		return Reconciliation{}, err
	}
	if next.Valid {
		parsed, err := time.Parse(time.RFC3339Nano, next.String)
		if err != nil {
			return Reconciliation{}, err
		}
		r.NextAttemptAt = parsed
	}
	if evidence.Valid {
		r.Evidence = json.RawMessage(evidence.String)
	}
	return r, nil
}

// OperationReconciliation returns a command's record, if it has one.
func (s *Store) OperationReconciliation(ctx context.Context, commandID string) (Reconciliation, bool, error) {
	r, err := scanReconciliation(s.db.QueryRowContext(ctx, reconciliationSelect+` WHERE command_id=?`, commandID))
	if errors.Is(err, sql.ErrNoRows) {
		return Reconciliation{}, false, nil
	}
	return r, err == nil, err
}

// DueReconciliations lists pending records due by now, earliest first.
func (s *Store) DueReconciliations(ctx context.Context, now time.Time, limit int) ([]Reconciliation, error) {
	rows, err := s.db.QueryContext(ctx, reconciliationSelect+` WHERE state='pending' AND next_attempt_at<=? ORDER BY next_attempt_at,command_id LIMIT ?`,
		now.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []Reconciliation
	for rows.Next() {
		r, err := scanReconciliation(rows)
		if err != nil {
			return nil, err
		}
		due = append(due, r)
	}
	return due, rows.Err()
}

// DeferReconciliation records a failed or inconclusive observation and the
// next attempt time; the record stays pending.
func (s *Store) DeferReconciliation(ctx context.Context, commandID, reason string, evidence json.RawMessage, next time.Time) error {
	var recorded any
	if len(evidence) != 0 {
		if !json.Valid(evidence) {
			return errInvalidCleanup
		}
		recorded = string(evidence)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE operation_reconciliations SET attempts=attempts+1,reason=?,next_attempt_at=?,
 evidence_json=COALESCE(?,evidence_json),updated_at=? WHERE command_id=? AND state='pending'`,
		nullableText(boundReason(reason)), next.UTC().Format(time.RFC3339Nano), recorded, time.Now().UTC().Format(time.RFC3339Nano), commandID)
	return err
}

func boundReason(reason string) string {
	if len(reason) <= maxPendingReason {
		return reason
	}
	cut := maxPendingReason
	for cut > 0 && reason[cut]&0xC0 == 0x80 {
		cut--
	}
	return reason[:cut]
}

// ErrSuperseded reports that a control cut the command off before its
// observation could apply: the evidence was kept as late evidence.
var ErrSuperseded = errors.New("the command was cut off; the observation is kept as late evidence")

// ApplyReconciliation applies a final classification in one transaction
// with the command's cutoff check. A cut-off command keeps the observation
// as late evidence and gets no proof. A proving classification also writes
// its own reconciliation report tuple, with result as its success body.
func (s *Store) ApplyReconciliation(ctx context.Context, commandID, classification string, evidence json.RawMessage, report *ReportBody) error {
	switch classification {
	case ProvedSuccess, ProvedFailure, DefiniteNoEffect, Unresolved:
	default:
		return errInvalidCleanup
	}
	if !json.Valid(evidence) || (report != nil) != (classification == ProvedSuccess || classification == ProvedFailure) {
		return errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM operation_reconciliations WHERE command_id=?`, commandID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if state == ReconcileSuperseded {
		// A control captured the command while the read was in flight: the
		// observation is kept as late evidence, never applied as proof.
		if _, err := tx.ExecContext(ctx, `UPDATE operation_reconciliations SET evidence_json=?,updated_at=? WHERE command_id=?`, string(evidence), now, commandID); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return ErrSuperseded
	}
	if state != ReconcilePending {
		return ErrPhase
	}
	if cutErr := requireUncutTx(ctx, tx, commandID); errors.Is(cutErr, ErrCutOff) {
		if _, err := tx.ExecContext(ctx, `UPDATE operation_reconciliations SET state='superseded',next_attempt_at=NULL,evidence_json=?,updated_at=? WHERE command_id=?`,
			string(evidence), now, commandID); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return ErrSuperseded
	} else if cutErr != nil {
		return cutErr
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operation_reconciliations SET state='resolved',classification=?,evidence_json=?,next_attempt_at=NULL,reason=NULL,updated_at=? WHERE command_id=?`,
		classification, string(evidence), now, commandID); err != nil {
		return err
	}
	if report != nil {
		report.Evidence = evidence
		body, err := json.Marshal(report)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO operation_reports(report_key,command_id,kind,effect_epoch,body_json,next_attempt_at,created_at)
 VALUES(?,?,'reconciliation',(SELECT core_authority_epoch FROM journals WHERE command_id=?),?,?,?)`,
			cleanupID("rpt_"), commandID, commandID, string(body), now, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// provedLocallyTx reports whether a command's outcome was proved by an
// applied reconciliation: a cancel then finds it as terminal as a
// succeeded or failed journal.
func provedLocallyTx(ctx context.Context, tx *sql.Tx, commandID string) (bool, error) {
	var found int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM operation_reconciliations WHERE command_id=? AND state='resolved'
 AND classification IN ('proved_success','proved_failure')`, commandID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// OrdinaryReportKey is the stable key of a command's one ordinary report,
// the same for a journaled command's tuple and a live report of a command
// with no journal.
func OrdinaryReportKey(commandID string) string { return "rpt_ord_" + commandID }

// ReconciliationReportKey is the stable key of a pre-journal launch
// uncertainty, persisted and sent as a reconciliation from the start.
func ReconciliationReportKey(commandID string) string { return "rpt_rcn_" + commandID }

// ReportBody is one report tuple's immutable body. An ordinary tuple
// carries the terminal; a reconciliation tuple carries the proved terminal
// and the bounded typed evidence it rests on.
type ReportBody struct {
	Terminal string          `json:"terminal"`
	Code     string          `json:"code,omitempty"`
	Summary  string          `json:"summary,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Evidence json.RawMessage `json:"evidence,omitempty"`
}

// OperationReport is one durable report tuple.
type OperationReport struct {
	Key, CommandID, Kind, State, Application string
	EffectEpoch                              int64
	Body                                     ReportBody
	Attempts                                 int
	NextAttemptAt                            time.Time
	// RejectionCount is how many times the core answered 400 to this report.
	RejectionCount int
}

const reportSelect = `SELECT report_key,command_id,kind,COALESCE(effect_epoch,0),body_json,state,COALESCE(application,''),attempts,next_attempt_at,rejection_count FROM operation_reports`

func scanReport(row interface{ Scan(...any) error }) (OperationReport, error) {
	var r OperationReport
	var body string
	var next sql.NullString
	if err := row.Scan(&r.Key, &r.CommandID, &r.Kind, &r.EffectEpoch, &body, &r.State, &r.Application, &r.Attempts, &next, &r.RejectionCount); err != nil {
		return OperationReport{}, err
	}
	if err := json.Unmarshal([]byte(body), &r.Body); err != nil {
		return OperationReport{}, err
	}
	if next.Valid {
		parsed, err := time.Parse(time.RFC3339Nano, next.String)
		if err != nil {
			return OperationReport{}, err
		}
		r.NextAttemptAt = parsed
	}
	return r, nil
}

// OrdinaryReport returns a command's ordinary report tuple, if its terminal
// wrote one.
func (s *Store) OrdinaryReport(ctx context.Context, commandID string) (OperationReport, bool, error) {
	r, err := scanReport(s.db.QueryRowContext(ctx, reportSelect+` WHERE command_id=? AND kind='ordinary'`, commandID))
	if errors.Is(err, sql.ErrNoRows) {
		return OperationReport{}, false, nil
	}
	return r, err == nil, err
}

// CommandReports lists every report tuple of a command, oldest first.
func (s *Store) CommandReports(ctx context.Context, commandID string) ([]OperationReport, error) {
	return s.listReports(ctx, ` WHERE command_id=? ORDER BY created_at,report_key`, commandID)
}

// PendingReports lists every unacknowledged tuple, oldest first, whatever
// its schedule: startup sends them all once.
func (s *Store) PendingReports(ctx context.Context, limit int) ([]OperationReport, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("pending report limit outside 1..1000")
	}
	return s.listReports(ctx, ` WHERE state='pending' ORDER BY created_at,report_key LIMIT ?`, limit)
}

// DueReports lists pending tuples due by now, earliest first. Report retries
// are scheduled per tuple, independent of any observation.
func (s *Store) DueReports(ctx context.Context, now time.Time, limit int) ([]OperationReport, error) {
	return s.listReports(ctx, ` WHERE state='pending' AND (next_attempt_at IS NULL OR next_attempt_at<=?) ORDER BY next_attempt_at,report_key LIMIT ?`,
		now.UTC().Format(time.RFC3339Nano), limit)
}

func (s *Store) listReports(ctx context.Context, where string, args ...any) ([]OperationReport, error) {
	rows, err := s.db.QueryContext(ctx, reportSelect+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []OperationReport
	for rows.Next() {
		r, err := scanReport(rows)
		if err != nil {
			return nil, err
		}
		reports = append(reports, r)
	}
	return reports, rows.Err()
}

// NextDue is the earliest time any pending observation, report or
// inspection cleanup is due, or the zero time when nothing is pending.
func (s *Store) NextDue(ctx context.Context) (time.Time, error) {
	var next sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT MIN(t) FROM (SELECT next_attempt_at t FROM operation_reconciliations WHERE state='pending'
 UNION ALL SELECT COALESCE(next_attempt_at,created_at) FROM operation_reports WHERE state='pending'
 UNION ALL SELECT COALESCE(next_attempt_at,started_at) FROM inspection_attempts WHERE state='unresolved' AND process_evidence IS NOT NULL)`).Scan(&next)
	if err != nil || !next.Valid {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, next.String)
}

// AcknowledgeReport records the core's receipt for a tuple. Repeats keep the
// first application.
func (s *Store) AcknowledgeReport(ctx context.Context, key, application string) error {
	switch application {
	case "applied", "duplicate", "late_evidence", "conflict_recorded":
	default:
		return errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE operation_reports SET state='acknowledged',application=?,acknowledged_at=?,next_attempt_at=NULL
 WHERE report_key=? AND state='pending'`, application, now, key); err != nil {
		return err
	}
	// A pre-journal reservation's report obligation ends with its tuple's
	// receipt.
	if _, err := tx.ExecContext(ctx, `UPDATE binding_reservations SET report_pending=0,updated_at=? WHERE report_pending=1
 AND command_id=(SELECT command_id FROM operation_reports WHERE report_key=? AND (kind='ordinary' OR report_key LIKE 'rpt_rcn_%'))`, now, key); err != nil {
		return err
	}
	return tx.Commit()
}

// ReservationReportPending reports whether a command's report is a
// pre-journal reservation outcome still owed to the core.
func (s *Store) ReservationReportPending(ctx context.Context, commandID string) (bool, error) {
	var found int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM binding_reservations WHERE command_id=? AND report_pending=1`, commandID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ResultRejectedCode and ResultRejectedSummary are the failed report that replaces a success report the core refused as
// invalid (too large, or not matching its schema). It is small, fixed text.
const (
	ResultRejectedCode    = "result_rejected"
	ResultRejectedSummary = "The result was too large or invalid for the room."
)

// RejectionOutcome says what RejectReport did with a report the core answered 400.
type RejectionOutcome string

const (
	// ReportReplaced: a success report's body was replaced by the failed result_rejected one; it stays pending and is sent
	// again at once. The large body is gone.
	ReportReplaced RejectionOutcome = "replaced"
	// ReportRejectedTerminal: the report can never be accepted (a replacement refused again, or a report that was not a
	// success); it is excluded from due selection and never sent again.
	ReportRejectedTerminal RejectionOutcome = "rejected_terminal"
	// ReportNotPending: nothing to do (already settled, or another kind of report).
	ReportNotPending RejectionOutcome = "not_pending"
)

// RejectReport handles the core's 400 invalid_request answer to an ordinary report, in one transaction. The first 400 on a
// success report replaces its body with the small failed one and keeps it pending (rejection_count 1), so the existing due
// and settle queries carry it unchanged and the command becomes failed in the core once that is accepted. A 400 on a
// replacement, or on a report that was already a failure, ends it in rejected_terminal. Other report kinds are untouched.
//
// Decision: replace durably instead of retrying or settling locally. Serves: never resend what can never succeed, and never
// leave a core command open. Evidence: reports of 1 to 2 MB were retried 407 times. Cost: one more terminal state.
func (s *Store) RejectReport(ctx context.Context, key string, now time.Time) (RejectionOutcome, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var kind, state, body string
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT kind,state,body_json,rejection_count FROM operation_reports WHERE report_key=?`, key).Scan(&kind, &state, &body, &count); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ReportNotPending, nil
		}
		return "", err
	}
	if kind != "ordinary" || state != "pending" {
		return ReportNotPending, nil
	}
	var parsed ReportBody
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return "", err
	}
	if parsed.Terminal == "succeeded" && count == 0 {
		replacement, err := json.Marshal(ReportBody{Terminal: "failed", Code: ResultRejectedCode, Summary: ResultRejectedSummary})
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE operation_reports SET body_json=?,rejection_count=1,attempts=0,next_attempt_at=? WHERE report_key=? AND state='pending'`,
			string(replacement), now.UTC().Format(time.RFC3339Nano), key); err != nil {
			return "", err
		}
		return ReportReplaced, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operation_reports SET state='rejected_terminal',rejection_count=rejection_count+1,next_attempt_at=NULL WHERE report_key=? AND state='pending'`, key); err != nil {
		return "", err
	}
	return ReportRejectedTerminal, tx.Commit()
}

// DeferReport schedules a tuple's next send after a failed attempt.
func (s *Store) DeferReport(ctx context.Context, key string, next time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE operation_reports SET attempts=attempts+1,next_attempt_at=? WHERE report_key=? AND state='pending'`,
		next.UTC().Format(time.RFC3339Nano), key)
	return err
}

// InspectionAttempt is one recorded inspection launch for an observation.
type InspectionAttempt struct {
	ID, CommandID, BindingID, State string
	Launched                        bool
}

// BeginInspection records an inspection before any launch, in a
// transaction that checks the command is still uncut and its binding is not
// being removed: a control admitted first refuses it, and one admitted
// later captures it as a creator.
func (s *Store) BeginInspection(ctx context.Context, commandID string, target ReconciliationTarget) (InspectionAttempt, error) {
	encoded, err := json.Marshal(target)
	if err != nil {
		return InspectionAttempt{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InspectionAttempt{}, err
	}
	defer tx.Rollback()
	if err := requireUncutTx(ctx, tx, commandID); err != nil {
		return InspectionAttempt{}, err
	}
	if target.BindingID != "" {
		b, err := getBindingTx(ctx, tx, target.BindingID)
		if err != nil {
			return InspectionAttempt{}, err
		}
		if b.BindingState == "removing" || b.BindingState == "removed" {
			return InspectionAttempt{}, ErrWorkerRemoving
		}
	}
	attempt := InspectionAttempt{ID: cleanupID("ins_"), CommandID: commandID, BindingID: target.BindingID, State: "attempted"}
	if _, err := tx.ExecContext(ctx, `INSERT INTO inspection_attempts(attempt_id,command_id,binding_id,target_json,state,started_at) VALUES(?,?,?,?,'attempted',?)`,
		attempt.ID, commandID, nullableText(target.BindingID), string(encoded), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return InspectionAttempt{}, err
	}
	return attempt, tx.Commit()
}

// MarkInspectionLaunched records the inspection process's identity before
// any read.
func (s *Store) MarkInspectionLaunched(ctx context.Context, attemptID string, processEvidence json.RawMessage) error {
	if !json.Valid(processEvidence) {
		return errInvalidCleanup
	}
	result, err := s.db.ExecContext(ctx, `UPDATE inspection_attempts SET launched=1,process_evidence=? WHERE attempt_id=? AND state='attempted'`, string(processEvidence), attemptID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrPhase
	}
	return nil
}

// CloseInspection ends an inspection: closed when it never launched or its
// process was proved stopped, unresolved when the stop could not be proved.
func (s *Store) CloseInspection(ctx context.Context, attemptID, state string) error {
	if state != "closed" && state != "unresolved" {
		return errInvalidCleanup
	}
	_, err := s.db.ExecContext(ctx, `UPDATE inspection_attempts SET state=?,ended_at=? WHERE attempt_id=? AND state IN ('attempted','unresolved')`,
		state, time.Now().UTC().Format(time.RFC3339Nano), attemptID)
	return err
}

// InspectionCut reports whether a control captured an inspection's command
// or binding after it began: its observation must not be applied.
func (s *Store) InspectionCut(ctx context.Context, attemptID string) (bool, error) {
	var found int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE r.kind='inspection' AND r.identity=? LIMIT 1`, attemptID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// InspectionRecord is a stored inspection attempt with its process
// evidence, for cleanup and startup settlement.
type InspectionRecord struct {
	InspectionAttempt
	ProcessEvidence json.RawMessage
	Attempts        int
}

const inspectionSelect = `SELECT attempt_id,COALESCE(command_id,''),COALESCE(binding_id,''),state,launched,process_evidence,attempts FROM inspection_attempts`

func scanInspection(row interface{ Scan(...any) error }) (InspectionRecord, error) {
	var r InspectionRecord
	var evidence sql.NullString
	if err := row.Scan(&r.ID, &r.CommandID, &r.BindingID, &r.State, &r.Launched, &evidence, &r.Attempts); err != nil {
		return InspectionRecord{}, err
	}
	if evidence.Valid {
		r.ProcessEvidence = json.RawMessage(evidence.String)
	}
	return r, nil
}

// Inspection returns one inspection attempt.
func (s *Store) Inspection(ctx context.Context, attemptID string) (InspectionRecord, bool, error) {
	r, err := scanInspection(s.db.QueryRowContext(ctx, inspectionSelect+` WHERE attempt_id=?`, attemptID))
	if errors.Is(err, sql.ErrNoRows) {
		return InspectionRecord{}, false, nil
	}
	return r, err == nil, err
}

// OpenInspections lists inspection attempts not yet closed; at startup none
// can still be running in this process.
func (s *Store) OpenInspections(ctx context.Context) ([]InspectionRecord, error) {
	rows, err := s.db.QueryContext(ctx, inspectionSelect+` WHERE state IN ('attempted','unresolved') ORDER BY started_at,attempt_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var open []InspectionRecord
	for rows.Next() {
		r, err := scanInspection(rows)
		if err != nil {
			return nil, err
		}
		open = append(open, r)
	}
	return open, rows.Err()
}

// MarkInspectionLaunching records, before the launch call, that a process
// may exist from now on: a later crash cannot be taken as never launched.
func (s *Store) MarkInspectionLaunching(ctx context.Context, attemptID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE inspection_attempts SET launched=1 WHERE attempt_id=? AND state='attempted'`, attemptID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrPhase
	}
	return nil
}

// RegisterInspectionProcess turns an inspection's captured process into a
// fenced cleanup resource. When a control captured the inspection, the
// process is linked to every open obligation still waiting for it; when all
// of those are final (closed by D9 or finished), it is a late creator with
// durable late evidence, stopped through the late path. late reports that.
func (s *Store) RegisterInspectionProcess(ctx context.Context, attemptID, identity string, evidence json.RawMessage) (string, bool, error) {
	if !json.Valid(evidence) {
		return "", false, errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	resourceID, err := ensureResourceTx(ctx, tx, ResourceProcess, identity)
	if err != nil {
		return "", false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT l.control_id,l.revision,l.disposition,o.outcome IS NULL FROM obligation_links l
 JOIN cleanup_resources r ON r.resource_id=l.resource_id
 JOIN obligation_results o ON o.control_id=l.control_id AND o.revision=l.revision
 WHERE r.kind='inspection' AND r.identity=?`, attemptID)
	if err != nil {
		return "", false, err
	}
	type covering struct {
		control  string
		revision int64
	}
	var open []covering
	captured := false
	for rows.Next() {
		var item covering
		var disposition string
		var revisionOpen bool
		if err := rows.Scan(&item.control, &item.revision, &disposition, &revisionOpen); err != nil {
			rows.Close()
			return "", false, err
		}
		captured = true
		if disposition == "pending" && revisionOpen {
			open = append(open, item)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return "", false, err
	}
	for _, item := range open {
		if err := linkResourceTx(ctx, tx, item.control, item.revision, resourceID, ActionStop); err != nil {
			return "", false, err
		}
	}
	late := captured && len(open) == 0
	if late {
		// A retried registration keeps the one late record.
		if _, err := tx.ExecContext(ctx, `INSERT INTO late_evidence(evidence_id,resource_id,kind,evidence_json,action,received_at)
 SELECT ?,?,?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM late_evidence WHERE resource_id=? AND action=?)`,
			cleanupID("evd_"), resourceID, ResourceProcess, string(evidence), ActionStop, time.Now().UTC().Format(time.RFC3339Nano), resourceID, ActionStop); err != nil {
			return "", false, err
		}
	}
	return resourceID, late, tx.Commit()
}

// ProcessStopProved reports whether an exact process identity has a stop
// proof.
func (s *Store) ProcessStopProved(ctx context.Context, identity string) (bool, error) {
	var found int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM resource_proofs p JOIN cleanup_resources r ON r.resource_id=p.resource_id
 WHERE r.kind='process' AND r.identity=? AND p.action='stop' LIMIT 1`, identity).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RecordReport persists a command's ordinary report tuple before its first
// send, when its terminal wrote none (a command with no journal: a
// pre-journal outcome, a query or a refusal). The first tuple stored wins
// and is returned: a retry replays it, never a reconstructed body.
func (s *Store) RecordReport(ctx context.Context, commandID string, effectEpoch int64, kind string, body ReportBody) (OperationReport, error) {
	key := OrdinaryReportKey(commandID)
	switch kind {
	case "ordinary":
	case "reconciliation":
		// An uncertain pre-journal outcome is itself the original command's
		// evidence for a later session, so it is never an ordinary report.
		key = ReconciliationReportKey(commandID)
	default:
		return OperationReport{}, errors.New("invalid report kind")
	}
	if !commandIDPattern.MatchString(commandID) {
		return OperationReport{}, errors.New("invalid command ID")
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return OperationReport{}, err
	}
	var epoch any
	if effectEpoch > 0 {
		epoch = effectEpoch
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO operation_reports(report_key,command_id,kind,effect_epoch,body_json,next_attempt_at,created_at)
 VALUES(?,?,?,?,?,?,?)`, key, commandID, kind, epoch, string(encoded), now, now); err != nil {
		return OperationReport{}, err
	}
	report, err := scanReport(s.db.QueryRowContext(ctx, reportSelect+` WHERE report_key=?`, key))
	if err == nil && report.State == "pending" {
		s.notifyWork()
	}
	return report, err
}

// AttachInspectionProcess associates an exact process identity with an
// inspection that has none yet (a failed launch that still yielded one, or
// a lost persistence), so a deferred retry can stop it.
func (s *Store) AttachInspectionProcess(ctx context.Context, attemptID string, processEvidence json.RawMessage) error {
	if !json.Valid(processEvidence) {
		return errInvalidCleanup
	}
	_, err := s.db.ExecContext(ctx, `UPDATE inspection_attempts SET launched=1,process_evidence=? WHERE attempt_id=? AND process_evidence IS NULL
 AND state IN ('attempted','unresolved')`, string(processEvidence), attemptID)
	return err
}

// DeferInspection keeps an inspection unresolved and schedules its next
// cleanup attempt; cleanup has its own durable schedule.
func (s *Store) DeferInspection(ctx context.Context, attemptID string, next time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE inspection_attempts SET state='unresolved',attempts=attempts+1,next_attempt_at=?,ended_at=COALESCE(ended_at,?)
 WHERE attempt_id=? AND state IN ('attempted','unresolved')`, next.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano), attemptID)
	return err
}

// DueInspections lists unresolved inspections with a recorded process whose
// cleanup is due.
func (s *Store) DueInspections(ctx context.Context, now time.Time, limit int) ([]InspectionRecord, error) {
	rows, err := s.db.QueryContext(ctx, inspectionSelect+` WHERE state='unresolved' AND process_evidence IS NOT NULL
 AND COALESCE(next_attempt_at,started_at)<=? ORDER BY next_attempt_at,attempt_id LIMIT ?`, now.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []InspectionRecord
	for rows.Next() {
		r, err := scanInspection(rows)
		if err != nil {
			return nil, err
		}
		due = append(due, r)
	}
	return due, rows.Err()
}

// RecoveryReportKey is the stable key of an automatic recovery's one report.
func RecoveryReportKey(commandID string) string { return "rpt_rec_" + commandID }

// recordRecoveryTerminalTx writes the recovery creator's one report tuple
// with its terminal, for the recovery authority's own finalizer. A recovery
// that never registered has no authority to report against and records none.
func recordRecoveryTerminalTx(ctx context.Context, tx *sql.Tx, j Journal) error {
	var epoch sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT core_authority_epoch FROM journals WHERE command_id=?`, j.CommandID).Scan(&epoch); err != nil {
		return err
	}
	if !epoch.Valid {
		return nil
	}
	body, err := json.Marshal(ReportBody{Terminal: j.Terminal, Code: j.FailureCode, Summary: j.FailureSummary, Result: rawOrNil(j.Result)})
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO operation_reports(report_key,command_id,kind,effect_epoch,body_json,next_attempt_at,created_at)
 VALUES(?,?,'recovery',?,?,?,?)`, RecoveryReportKey(j.CommandID), j.CommandID, epoch.Int64, string(body), now, now)
	return err
}

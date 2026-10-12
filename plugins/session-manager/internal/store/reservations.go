package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

var reservationMemberPattern = regexp.MustCompile(`^mem_[0-9a-hjkmnp-tv-z]{26}$`)

// BindingReservation owns the pre-journal process attempt. Its terminal result
// stays stable; later cleanup evidence will belong to P3's cleanup obligation.
type BindingReservation struct {
	BindingID, CommandID, InputDigest, Operation          string
	ProfileID, AdapterID, SubjectNamespace, NativeLocator string
	State, RegisteredMemberID                             string
	RegisteredMemberEpoch                                 int64
	AttemptStartedAt                                      *time.Time
	ProcessEvidence                                       *nativeprocess.Identity
	TerminalCode, TerminalSummary                         string
	ReportPending                                         bool
	// CoreAuthorityEpoch is the core effect epoch the command was dispatched
	// with, or 0 when none was issued.
	CoreAuthorityEpoch   int64
	CreatedAt, UpdatedAt time.Time
	attemptNonce         string
}

// ReservationAttempt identifies the launcher that won an attempt; only that
// launcher holds it, and every owner-checked mutation compares it. Inventory
// reads do not return it, so reading a record never confers ownership.
// Startup recovery rotates it, fencing launchers of the previous process.
type ReservationAttempt struct {
	nonce    string
	recovery bool
}

func newReservationAttempt() (ReservationAttempt, error) {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ReservationAttempt{}, err
	}
	return ReservationAttempt{nonce: hex.EncodeToString(nonce[:])}, nil
}

func (r BindingReservation) owns(a ReservationAttempt) bool { return r.attemptNonce == a.nonce }

type BindingReservationRequest struct {
	CommandID, InputDigest, Operation                     string
	ProfileID, AdapterID, SubjectNamespace, NativeLocator string
}

// ReserveBinding is idempotent by the whole supplied identity, before any
// launch or native observation is needed. An unresolved exact enrollment owns
// its native locator across commands and restarts.
func (s *Store) ReserveBinding(ctx context.Context, request BindingReservationRequest) (BindingReservation, bool, error) {
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return BindingReservation{}, false, err
	}
	if !profileIDPattern.MatchString(request.ProfileID) || !tokenPattern.MatchString(request.AdapterID) ||
		!namespacePattern.MatchString(request.SubjectNamespace) ||
		(request.Operation != "worker.spawn" && request.Operation != "worker.enroll") ||
		(request.Operation == "worker.enroll") != (request.NativeLocator != "") ||
		(request.NativeLocator != "" && !validText(request.NativeLocator, 4096)) {
		return BindingReservation{}, false, errors.New("invalid binding reservation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BindingReservation{}, false, err
	}
	defer tx.Rollback()
	if err := requireNotAbandonedTx(ctx, tx, request.CommandID); err != nil {
		return BindingReservation{}, false, err
	}
	previous, found, err := reservationTx(ctx, tx, request.CommandID)
	if err != nil {
		return BindingReservation{}, false, err
	}
	if found {
		if previous.InputDigest != request.InputDigest || previous.Operation != request.Operation ||
			previous.ProfileID != request.ProfileID || previous.AdapterID != request.AdapterID ||
			previous.SubjectNamespace != request.SubjectNamespace || previous.NativeLocator != request.NativeLocator {
			return BindingReservation{}, false, ErrCommandConflict
		}
		return previous, true, nil
	}
	if _, found, err := getJournalTx(ctx, tx, request.CommandID); err != nil {
		return BindingReservation{}, false, err
	} else if found {
		return BindingReservation{}, false, ErrCommandConflict
	}
	if request.NativeLocator != "" {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM bindings WHERE adapter_id=? AND subject_namespace=? AND native_locator=?`, request.AdapterID, request.SubjectNamespace, request.NativeLocator).Scan(&count); err != nil {
			return BindingReservation{}, false, err
		}
		if count != 0 {
			return BindingReservation{}, false, ErrIdentity
		}
	}
	id, err := newBindingID()
	if err != nil {
		return BindingReservation{}, false, err
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO binding_reservations(binding_id,command_id,input_digest,operation,profile_id,adapter_id,subject_namespace,native_locator,state,created_at,updated_at,core_authority_epoch) VALUES(?,?,?,?,?,?,?,?,'reserved',?,?,?)`, id, request.CommandID, request.InputDigest, request.Operation, request.ProfileID, request.AdapterID, request.SubjectNamespace, nullableIdentity(request.NativeLocator), stamp, stamp, coreAuthority(ctx))
	if isUnique(err) {
		return BindingReservation{}, false, ErrIdentity
	}
	if err != nil {
		return BindingReservation{}, false, err
	}
	value, _, err := reservationTx(ctx, tx, request.CommandID)
	if err != nil {
		return BindingReservation{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return BindingReservation{}, false, err
	}
	return value, false, nil
}

// RegisterReservation persists the original exact link, including unlinked,
// without deriving an incarnation from a subject during recovery.
func (s *Store) RegisterReservation(ctx context.Context, commandID, memberID string, memberEpoch int64) error {
	if (memberID == "") != (memberEpoch == 0) || memberEpoch < 0 ||
		(memberID != "" && !reservationMemberPattern.MatchString(memberID)) {
		return errors.New("invalid registered incarnation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireNotAbandonedTx(ctx, tx, commandID); err != nil {
		return err
	}
	r, found, err := reservationTx(ctx, tx, commandID)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if tombstoned, err := bindingTombstonedTx(ctx, tx, r.BindingID); err != nil {
		return err
	} else if tombstoned {
		return ErrWorkerRemoving
	}
	if r.Operation == "worker.spawn" && memberID != "" {
		return ErrIdentity
	}
	if r.State != "reserved" {
		if r.RegisteredMemberID == memberID && r.RegisteredMemberEpoch == memberEpoch && (r.State == "registered" || r.State == "launch_attempted" || r.State == "consumed") {
			return nil
		}
		return ErrPhase
	}
	_, err = tx.ExecContext(ctx, `UPDATE binding_reservations SET state='registered',registered_member_id=?,registered_member_epoch=?,updated_at=? WHERE command_id=?`, nullableIdentity(memberID), nullableEpoch(memberEpoch), time.Now().UTC().Format(time.RFC3339Nano), commandID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func nullableEpoch(epoch int64) any {
	if epoch == 0 {
		return nil
	}
	return epoch
}

func nullableIdentity(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// bindingIDForCreateTx prevents a journal-first caller from bypassing an
// existing pre-journal attempt. A launch-first caller must own the exact
// reservation, including its recorded process, before consuming it.
func bindingIDForCreateTx(ctx context.Context, tx *sql.Tx, reservedID string, attempt ReservationAttempt, request BindingReservationRequest) (string, *BindingReservation, error) {
	r, found, err := reservationTx(ctx, tx, request.CommandID)
	if err != nil {
		return "", nil, err
	}
	if !found {
		if reservedID != "" {
			return "", nil, ErrCommandConflict
		}
		if request.NativeLocator != "" {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM binding_reservations WHERE adapter_id=? AND subject_namespace=? AND native_locator=? AND state IN ('reserved','registered','launch_attempted','launch_unresolved')`, request.AdapterID, request.SubjectNamespace, request.NativeLocator).Scan(&count); err != nil {
				return "", nil, err
			}
			if count != 0 {
				return "", nil, ErrIdentity
			}
		}
		id, err := newBindingID()
		return id, nil, err
	}
	if reservedID == "" || r.BindingID != reservedID || r.InputDigest != request.InputDigest ||
		r.Operation != request.Operation || r.ProfileID != request.ProfileID || r.AdapterID != request.AdapterID ||
		r.SubjectNamespace != request.SubjectNamespace || r.NativeLocator != request.NativeLocator {
		return "", nil, ErrCommandConflict
	}
	if r.State != "launch_attempted" || r.ProcessEvidence == nil || !r.owns(attempt) || attempt.recovery {
		return "", nil, ErrPhase
	}
	return r.BindingID, &r, nil
}

// The binding, journal, transferred process evidence and consumed marker all
// commit together. A failed insertion leaves the original attempt owned.
func consumeReservationTx(ctx context.Context, tx *sql.Tx, r *BindingReservation) error {
	if r == nil {
		return nil
	}
	journal, found, err := getJournalTx(ctx, tx, r.CommandID)
	if err != nil {
		return err
	}
	if !found || journal.BindingID != r.BindingID || r.ProcessEvidence == nil {
		return ErrCommandConflict
	}
	identity, err := json.Marshal(r.ProcessEvidence)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_processes(binding_id,command_id,acquisition_id,identity,exited) VALUES(?,?,?,?,0)`, r.BindingID, r.CommandID, AcquisitionID(journal), identity); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE binding_reservations SET state='consumed',updated_at=? WHERE command_id=? AND state='launch_attempted'`, time.Now().UTC().Format(time.RFC3339Nano), r.CommandID)
	return requireAttemptChange(result, err)
}

// AttemptReservation is a set-once write-ahead boundary. Even an exact replay
// cannot acquire it a second time; callers must single-flight before this call.
func (s *Store) AttemptReservation(ctx context.Context, commandID string) (ReservationAttempt, error) {
	attempt, err := newReservationAttempt()
	if err != nil {
		return ReservationAttempt{}, err
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.db.ExecContext(ctx, `UPDATE binding_reservations SET state='launch_attempted',attempt_nonce=?,attempt_started_at=?,updated_at=? WHERE command_id=? AND state='registered'
 AND NOT EXISTS (SELECT 1 FROM binding_controls WHERE source='abandon' AND target_command_id=?)`, attempt.nonce, stamp, stamp, commandID, commandID)
	if err := requireAttemptChange(result, err); err != nil {
		return ReservationAttempt{}, err
	}
	return attempt, nil
}

func requireAttemptChange(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrPhase
	}
	return nil
}

func (s *Store) RecordReservationProcess(ctx context.Context, commandID string, attempt ReservationAttempt, identity nativeprocess.Identity) error {
	if !identity.Valid() {
		return errors.New("invalid reservation process identity")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, found, err := reservationTx(ctx, tx, commandID)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if r.State != "launch_attempted" || !r.owns(attempt) || attempt.recovery {
		return ErrPhase
	}
	if r.ProcessEvidence != nil {
		if *r.ProcessEvidence == identity {
			return nil
		}
		return ErrCommandConflict
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE binding_reservations SET process_evidence=?,updated_at=? WHERE command_id=?`, encoded, time.Now().UTC().Format(time.RFC3339Nano), commandID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// FinishReservation keeps uncertainty separate from a proved pre-create
// failure. An absence claim without the exact recorded identity fails closed.
func (s *Store) FinishReservation(ctx context.Context, commandID string, attempt ReservationAttempt, code, summary string, absent *nativeprocess.Identity) error {
	if !validText(code, 128) || !validText(summary, 1024) {
		return errors.New("invalid reservation failure")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, found, err := reservationTx(ctx, tx, commandID)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if !r.owns(attempt) {
		return ErrPhase
	}
	if r.State == "failed" || r.State == "launch_unresolved" {
		if r.TerminalCode == code && r.TerminalSummary == summary {
			return nil
		}
		return ErrCommandConflict
	}
	state := "failed"
	if r.State == "launch_attempted" {
		state = "launch_unresolved"
		if absent != nil {
			if r.ProcessEvidence == nil || *r.ProcessEvidence != *absent {
				return ErrCommandConflict
			}
			state = "failed"
		}
	} else if r.State != "reserved" && r.State != "registered" {
		return ErrPhase
	}
	_, err = tx.ExecContext(ctx, `UPDATE binding_reservations SET state=?,terminal_code=?,terminal_summary=?,report_pending=1,updated_at=? WHERE command_id=?`, state, code, summary, time.Now().UTC().Format(time.RFC3339Nano), commandID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) BindingReservation(ctx context.Context, commandID string) (BindingReservation, bool, error) {
	return scanReservation(s.db.QueryRowContext(ctx, reservationSelect+` WHERE command_id=?`, commandID))
}

// ListAttemptedReservations is inventory, not launch or finish authority.
func (s *Store) ListAttemptedReservations(ctx context.Context) ([]BindingReservation, error) {
	return s.listReservations(ctx, ` WHERE state='launch_attempted' ORDER BY created_at,command_id`, nil)
}

type ReservationRecovery struct {
	Reservation BindingReservation
	Attempt     ReservationAttempt
}

// ClaimReservationRecovery runs at most once per opened Store, before command
// admission. Later calls return no work and cannot fence live commands. A
// startup failure stays fatal for this Store; reopening starts a new lifetime.
func (s *Store) ClaimReservationRecovery(ctx context.Context) ([]ReservationRecovery, error) {
	var result []ReservationRecovery
	s.reservationRecoveryOnce.Do(func() {
		result, s.reservationRecoveryErr = s.claimReservationRecovery(ctx)
	})
	return result, s.reservationRecoveryErr
}

// Pre-attempt commands fail without losing their registration link. Attempt
// ownership is rotated for observation only, never another launch.
func (s *Store) claimReservationRecovery(ctx context.Context) ([]ReservationRecovery, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE binding_reservations SET state='failed',terminal_code='manager_restarted',terminal_summary='the manager restarted before launch was attempted',report_pending=1,updated_at=? WHERE state IN ('reserved','registered')`, stamp); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, reservationSelect+` WHERE state='launch_attempted' ORDER BY created_at,command_id`)
	if err != nil {
		return nil, err
	}
	var result []ReservationRecovery
	for rows.Next() {
		r, _, err := scanReservation(rows)
		if err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		a, err := newReservationAttempt()
		if err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		a.recovery = true
		result = append(result, ReservationRecovery{Reservation: r, Attempt: a})
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	for _, item := range result {
		if _, err := tx.ExecContext(ctx, `UPDATE binding_reservations SET attempt_nonce=? WHERE command_id=?`, item.Attempt.nonce, item.Reservation.CommandID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// ListPendingReservationReports lists pre-journal outcomes still owed to
// the core that have no report tuple yet. Recording a tuple removes a
// reservation from this list whether or not its receipt has arrived, so a
// caller drains it page by page; the tuple then carries the obligation.
func (s *Store) ListPendingReservationReports(ctx context.Context, limit int) ([]BindingReservation, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("pending reservation report limit outside 1..1000")
	}
	return s.listReservations(ctx, ` WHERE report_pending=1 AND state IN ('failed','launch_unresolved')
 AND NOT EXISTS (SELECT 1 FROM operation_reports o WHERE o.command_id=binding_reservations.command_id AND o.kind='ordinary')
 ORDER BY created_at,command_id LIMIT ?`, []any{limit})
}

func (s *Store) listReservations(ctx context.Context, suffix string, arguments []any) ([]BindingReservation, error) {
	rows, err := s.db.QueryContext(ctx, reservationSelect+suffix, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]BindingReservation, 0)
	for rows.Next() {
		r, _, err := scanReservation(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// MarkReservationReportSettled affects only the pre-journal report. It never
// makes an uncertain journal eligible for the core's one-time late proof.
func (s *Store) MarkReservationReportSettled(ctx context.Context, commandID string) error {
	if !commandIDPattern.MatchString(commandID) {
		return errors.New("invalid command ID")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE binding_reservations SET report_pending=0 WHERE command_id=? AND state IN ('failed','launch_unresolved')`, commandID)
	return err
}

func reservationTx(ctx context.Context, tx *sql.Tx, commandID string) (BindingReservation, bool, error) {
	return scanReservation(tx.QueryRowContext(ctx, reservationSelect+` WHERE command_id=?`, commandID))
}

const reservationSelect = `SELECT binding_id,command_id,input_digest,operation,profile_id,adapter_id,subject_namespace,coalesce(native_locator,''),state,coalesce(registered_member_id,''),coalesce(registered_member_epoch,0),attempt_started_at,process_evidence,terminal_code,terminal_summary,report_pending,created_at,updated_at,coalesce(attempt_nonce,''),coalesce(core_authority_epoch,0) FROM binding_reservations`

func scanReservation(row scanner) (BindingReservation, bool, error) {
	var r BindingReservation
	var started sql.NullString
	var encoded []byte
	var created, updated string
	err := row.Scan(&r.BindingID, &r.CommandID, &r.InputDigest, &r.Operation, &r.ProfileID, &r.AdapterID, &r.SubjectNamespace, &r.NativeLocator,
		&r.State, &r.RegisteredMemberID, &r.RegisteredMemberEpoch, &started, &encoded, &r.TerminalCode, &r.TerminalSummary, &r.ReportPending, &created, &updated, &r.attemptNonce, &r.CoreAuthorityEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return BindingReservation{}, false, nil
	}
	if err != nil {
		return BindingReservation{}, false, err
	}
	r.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return BindingReservation{}, false, err
	}
	r.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return BindingReservation{}, false, err
	}
	if started.Valid {
		value, err := time.Parse(time.RFC3339Nano, started.String)
		if err != nil {
			return BindingReservation{}, false, err
		}
		r.AttemptStartedAt = &value
	}
	if encoded != nil {
		var identity nativeprocess.Identity
		if err := json.Unmarshal(encoded, &identity); err != nil {
			return BindingReservation{}, false, err
		}
		if !identity.Valid() {
			return BindingReservation{}, false, errors.New("invalid stored reservation process identity")
		}
		r.ProcessEvidence = &identity
	}
	return r, true, nil
}

package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/4piu/agent-teamup/internal/identity"
)

var ErrRecoveryAuthorityConflict = errors.New("recovery authority conflicts with current state")

type RecoveryAuthorityReportRequest struct {
	ReportKey       string          `json:"report_key"`
	EffectAuthority EffectAuthority `json:"effect_authority"`
	State           string          `json:"state"`
	Result          json.RawMessage `json:"result"`
	Failure         json.RawMessage `json:"failure"`
}
type RecoveryAuthorityReportReceipt struct {
	ReportKey   string `json:"report_key"`
	Application string `json:"application"`
	Replayed    bool   `json:"replayed"`
}
type RecoveryAuthorityReportResult struct {
	EffectAuthority EffectAuthority                `json:"effect_authority"`
	State           string                         `json:"state"`
	Report          RecoveryAuthorityReportReceipt `json:"report"`
}

type EffectAuthority struct {
	CommandID string `json:"command_id"`
	Epoch     int64  `json:"epoch"`
}

func validEffectAuthority(a EffectAuthority) bool {
	return validControlCorrelation(a.CommandID) && a.Epoch > 0
}

func (r *Repository) authorizeEffectTx(ctx context.Context, tx *sql.Tx, actor ManagedServiceActor, a EffectAuthority, operations ...string) (string, error) {
	if !validEffectAuthority(a) {
		return "", fmt.Errorf("%w: invalid effect_authority", ErrInvalidRequest)
	}
	if strings.HasPrefix(a.CommandID, "cmd_manager_recovery_") {
		var service, session, state string
		var epoch, rev, stops int64
		err := tx.QueryRowContext(ctx, `SELECT service_id,issuing_session_id,state,epoch,enablement_revision,intentional_stop_count FROM managed_recovery_authorities WHERE service_id=? AND command_id=?`, actor.ServiceID, a.CommandID).Scan(&service, &session, &state, &epoch, &rev, &stops)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrConflict
		}
		if err != nil {
			return "", err
		}
		if service != actor.ServiceID || session != actor.SessionID || state != "active" || epoch != a.Epoch || rev != actor.EnablementRevision {
			return "", ErrConflict
		}
		return "manager_recovery", nil
	}
	if identity.Validate(a.CommandID, "cmd") != nil {
		return "", fmt.Errorf("%w: invalid effect_authority command_id", ErrInvalidRequest)
	}
	var service, session, operation, state string
	var epoch int64
	var cutoff sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT service_id,service_session_id,operation_id,state,effect_epoch,effect_cutoff_reason FROM plugin_service_commands WHERE command_id=?`, a.CommandID).Scan(&service, &session, &operation, &state, &epoch, &cutoff)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrConflict
	}
	if err != nil {
		return "", err
	}
	allowed := false
	for _, op := range operations {
		allowed = allowed || operation == op
	}
	if service != actor.ServiceID || session != actor.SessionID || state != "dispatched" || cutoff.Valid || epoch != a.Epoch || !allowed {
		return "", ErrConflict
	}
	return "core_command", nil
}

type RecoveryServiceContext struct {
	ServiceID            string `json:"service_id"`
	EnablementRevision   int64  `json:"enablement_revision"`
	IntentionalStopCount int64  `json:"intentional_stop_count"`
}
type RecoveryAuthorityRequest struct {
	CommandID       string                 `json:"command_id"`
	BindingID       string                 `json:"binding_id"`
	BindingRevision int64                  `json:"binding_revision"`
	MemberID        string                 `json:"member_id"`
	MemberEpoch     int64                  `json:"member_epoch"`
	SourceOwner     ManagedControlOwner    `json:"source_owner"`
	ServiceContext  RecoveryServiceContext `json:"service_context"`
	HoldID          string                 `json:"hold_id"`
}
type RecoveryAuthorityResult struct {
	EffectAuthority EffectAuthority `json:"effect_authority"`
	State           string          `json:"state"`
	Replayed        bool            `json:"replayed"`
}

func (r *Repository) RegisterRecoveryAuthority(ctx context.Context, actor ManagedServiceActor, req RecoveryAuthorityRequest) (RecoveryAuthorityResult, error) {
	if !strings.HasPrefix(req.CommandID, "cmd_manager_recovery_") || !validControlCorrelation(req.CommandID) || !validControlCorrelation(req.BindingID) || req.BindingRevision < 1 || req.MemberEpoch < 1 || req.SourceOwner.ControlMode != "byoc" || req.SourceOwner.Revision < 1 || req.ServiceContext.EnablementRevision < 1 || req.ServiceContext.IntentionalStopCount < 0 || req.HoldID != "res:"+req.CommandID {
		return RecoveryAuthorityResult{}, ErrInvalidRequest
	}
	encoded, _ := json.Marshal(req)
	sum := sha256.Sum256(encoded)
	r.mu.Lock()
	defer r.mu.Unlock()
	var out RecoveryAuthorityResult
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		var fingerprint []byte
		var state string
		var epoch int64
		err := tx.QueryRowContext(ctx, `SELECT request_fingerprint,state,epoch FROM managed_recovery_authorities WHERE service_id=? AND command_id=?`, actor.ServiceID, req.CommandID).Scan(&fingerprint, &state, &epoch)
		if err == nil {
			if string(fingerprint) != string(sum[:]) {
				return ErrIdempotencyConflict
			}
			out = RecoveryAuthorityResult{EffectAuthority: EffectAuthority{req.CommandID, epoch}, State: state, Replayed: true}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if req.ServiceContext.ServiceID != actor.ServiceID || req.ServiceContext.EnablementRevision != actor.EnablementRevision {
			return ErrRecoveryAuthorityConflict
		}
		var stops int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM plugin_service_sessions WHERE service_id=? AND close_code IN ('server_shutdown','plugin_disabled','operator_stop')`, actor.ServiceID).Scan(&stops); err != nil {
			return err
		}
		if stops != req.ServiceContext.IntentionalStopCount {
			return ErrRecoveryAuthorityConflict
		}
		if err := requireUnretiredBindingTx(ctx, tx, actor.ServiceID, req.BindingID); err != nil {
			return err
		}
		b, err := loadWorkerBindingTx(ctx, tx, req.BindingID)
		if err != nil {
			return err
		}
		if b.ServiceID.String != actor.ServiceID || b.MemberID != req.MemberID || b.MemberEpoch != req.MemberEpoch {
			return ErrRecoveryAuthorityConflict
		}
		if err := requireCurrentIncarnationTx(ctx, tx, req.MemberID, req.MemberEpoch); err != nil {
			return err
		}
		owner, err := loadManagedControlTx(ctx, tx, req.MemberID)
		if err != nil {
			return err
		}
		if owner == nil || owner.ControlMode != "byoc" || !sameManagedOwner(*owner, req.SourceOwner) {
			return ErrRecoveryAuthorityConflict
		}
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM service_work_holds WHERE service_id=? AND hold_id=? AND released_at_us IS NULL)`, actor.ServiceID, req.HoldID).Scan(&held); err != nil {
			return err
		}
		if !held {
			return ErrRecoveryAuthorityConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO managed_recovery_authorities(command_id,service_id,issuing_session_id,enablement_revision,intentional_stop_count,binding_id,binding_revision,member_id,member_epoch,source_service_id,source_enablement_revision,source_binding_id,source_acquisition_id,source_revision,hold_id,request_fingerprint,created_at_us) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, req.CommandID, actor.ServiceID, actor.SessionID, actor.EnablementRevision, stops, req.BindingID, req.BindingRevision, req.MemberID, req.MemberEpoch, req.SourceOwner.ServiceID, req.SourceOwner.EnablementRevision, req.SourceOwner.BindingID, req.SourceOwner.AcquisitionID, req.SourceOwner.Revision, req.HoldID, sum[:], r.now().UnixMicro())
		if err == nil {
			out = RecoveryAuthorityResult{EffectAuthority: EffectAuthority{req.CommandID, 1}, State: "active"}
		}
		return err
	})
	return out, err
}

func (r *Repository) ReportRecoveryAuthorityResult(ctx context.Context, actor ManagedServiceActor, commandID string, req RecoveryAuthorityReportRequest) (RecoveryAuthorityReportResult, error) {
	if commandID == "" || !validControlCorrelation(req.ReportKey) || req.EffectAuthority.CommandID != commandID || req.EffectAuthority.Epoch < 1 || (req.State != "succeeded" && req.State != "failed" && req.State != "outcome_unknown") || (req.State == "succeeded") != (len(req.Result) > 0 && string(req.Result) != "null") || (req.State == "succeeded") == (len(req.Failure) > 0 && string(req.Failure) != "null") {
		return RecoveryAuthorityReportResult{}, ErrInvalidRequest
	}
	body, err := json.Marshal(req)
	if err != nil {
		return RecoveryAuthorityReportResult{}, err
	}
	digest := sha256.Sum256(body)
	r.mu.Lock()
	defer r.mu.Unlock()
	out := RecoveryAuthorityReportResult{EffectAuthority: req.EffectAuthority, Report: RecoveryAuthorityReportReceipt{ReportKey: req.ReportKey}}
	conflict := false
	err = r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeCleanupServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		var stored []byte
		var application string
		err := tx.QueryRowContext(ctx, `SELECT request_digest_sha256,application FROM recovery_authority_report_ledger WHERE service_id=? AND command_id=? AND report_key=?`, actor.ServiceID, commandID, req.ReportKey).Scan(&stored, &application)
		if err == nil {
			if string(stored) != string(digest[:]) {
				return ErrIdempotencyConflict
			}
			out.Report.Application = application
			out.Report.Replayed = true
			return tx.QueryRowContext(ctx, `SELECT state FROM managed_recovery_authorities WHERE service_id=? AND command_id=?`, actor.ServiceID, commandID).Scan(&out.State)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var state string
		var epoch int64
		if err := tx.QueryRowContext(ctx, `SELECT state,epoch FROM managed_recovery_authorities WHERE service_id=? AND command_id=?`, actor.ServiceID, commandID).Scan(&state, &epoch); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if epoch != req.EffectAuthority.Epoch {
			return ErrConflict
		}
		application = "applied"
		next := state
		switch {
		case state == "cut_off":
			application = "late_evidence"
		case state == "succeeded" || state == "failed":
			if state == req.State {
				application = "duplicate"
			} else {
				application = "conflict_recorded"
				conflict = true
			}
		case state == "active" || state == "outcome_unknown":
			next = req.State
		default:
			return ErrInvariant
		}
		if application == "applied" {
			if _, err := tx.ExecContext(ctx, `UPDATE managed_recovery_authorities SET state=? WHERE service_id=? AND command_id=?`, next, actor.ServiceID, commandID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_authority_report_ledger(service_id,command_id,report_key,service_session_id,request_digest_sha256,body_json,application,received_at_us) VALUES(?,?,?,?,?,?,?,?)`, actor.ServiceID, commandID, req.ReportKey, actor.SessionID, digest[:], string(body), application, r.now().UnixMicro()); err != nil {
			return err
		}
		out.State = next
		out.Report.Application = application
		return nil
	})
	if err != nil {
		return out, err
	}
	if conflict {
		return out, ErrConflict
	}
	return out, nil
}

func sameManagedOwner(a, b ManagedControlOwner) bool {
	return a.ServiceID == b.ServiceID && a.EnablementRevision == b.EnablementRevision && a.BindingID == b.BindingID && a.AcquisitionID == b.AcquisitionID && a.Revision == b.Revision
}

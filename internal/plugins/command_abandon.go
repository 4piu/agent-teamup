package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

var ErrServiceCommandRevisionConflict = errors.New("service command revision is stale")

type AbandonServiceCommandRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	Confirm          bool   `json:"confirm"`
	IdempotencyKey   string `json:"-"`
}
type ServiceCommandAbandon struct {
	ControlID string `json:"control_id,omitempty"`
	Outcome   string `json:"outcome"`
	Cleanup   string `json:"cleanup,omitempty"`
}
type AbandonServiceCommandResult struct {
	Command  ServiceCommand        `json:"command"`
	Abandon  ServiceCommandAbandon `json:"abandon"`
	Replayed bool                  `json:"replayed"`
}

type abandonTarget struct {
	bindingID          sql.NullString
	memberID           sql.NullString
	memberEpoch        sql.NullInt64
	ownerAcquisitionID sql.NullString
}

func resolveAbandonTarget(ctx context.Context, tx *sql.Tx, command ServiceCommand) (abandonTarget, error) {
	var rows *sql.Rows
	var err error
	switch command.OperationID {
	case "worker.spawn", "worker.enroll":
		rows, err = tx.QueryContext(ctx, `SELECT b.binding_id,b.member_id,b.member_epoch,o.owner_acquisition_id
FROM worker_bindings b LEFT JOIN agent_control_owners o
ON o.owner_service_id=b.service_id AND o.owner_binding_id=b.binding_id AND o.authority_command_id=b.command_id
WHERE b.service_id=? AND b.command_id=? ORDER BY b.binding_id,o.member_id LIMIT 2`, command.ServiceID, command.ID)
	case "controller.acquire":
		rows, err = tx.QueryContext(ctx, `SELECT o.owner_binding_id,o.member_id,b.member_epoch,o.owner_acquisition_id FROM agent_control_owners o JOIN worker_bindings b ON b.binding_id=o.owner_binding_id WHERE o.owner_service_id=? AND o.authority_command_id=? ORDER BY o.member_id LIMIT 2`, command.ServiceID, command.ID)
	default:
		return abandonTarget{}, nil
	}
	if err != nil {
		return abandonTarget{}, err
	}
	defer rows.Close()
	var target abandonTarget
	if !rows.Next() {
		return target, rows.Err()
	}
	if err := rows.Scan(&target.bindingID, &target.memberID, &target.memberEpoch, &target.ownerAcquisitionID); err != nil {
		return target, err
	}
	if rows.Next() {
		return abandonTarget{}, ErrServiceCommandStateConflict
	}
	return target, rows.Err()
}

func prepareAbandonRequest(req AbandonServiceCommandRequest) ([32]byte, error) {
	if req.ExpectedRevision < 1 || !req.Confirm {
		return [32]byte{}, fmt.Errorf("%w: expected_revision and confirm:true are required", ErrServiceCommandInvalid)
	}
	if err := validateIdempotencyKey(req.IdempotencyKey); err != nil {
		return [32]byte{}, err
	}
	b, _ := json.Marshal(struct {
		ExpectedRevision int64 `json:"expected_revision"`
		Confirm          bool  `json:"confirm"`
	}{req.ExpectedRevision, req.Confirm})
	return sha256.Sum256(b), nil
}

func (repository *ProjectRepository) AbandonServiceCommand(ctx context.Context, actor session.Session, commandID string, req AbandonServiceCommandRequest) (AbandonServiceCommandResult, error) {
	if err := identity.Validate(commandID, "cmd"); err != nil {
		return AbandonServiceCommandResult{}, fmt.Errorf("%w: command ID", ErrServiceCommandInvalid)
	}
	digest, err := prepareAbandonRequest(req)
	if err != nil {
		return AbandonServiceCommandResult{}, err
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return AbandonServiceCommandResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	role, memberID, scope, err := repository.authorizeServiceCommandCaller(ctx, tx, actor, now)
	if err != nil {
		return AbandonServiceCommandResult{}, err
	}
	var storedDigest []byte
	var storedJSON string
	err = tx.QueryRowContext(ctx, `SELECT request_digest_sha256,result_json FROM service_command_abandon_admissions WHERE actor_scope=? AND command_id=? AND idempotency_key=?`, scope, commandID, req.IdempotencyKey).Scan(&storedDigest, &storedJSON)
	if err == nil {
		if !bytes.Equal(storedDigest, digest[:]) {
			return AbandonServiceCommandResult{}, ErrServiceCommandIdempotencyConflict
		}
		var out AbandonServiceCommandResult
		if err := json.Unmarshal([]byte(storedJSON), &out); err != nil {
			return out, err
		}
		out.Replayed = true
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AbandonServiceCommandResult{}, err
	}
	command, _, err := readServiceCommandByID(ctx, tx, commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return AbandonServiceCommandResult{}, ErrServiceCommandNotFound
	}
	if err != nil {
		return AbandonServiceCommandResult{}, err
	}
	var requesterScope string
	if err := tx.QueryRowContext(ctx, `SELECT requester_scope FROM plugin_service_commands WHERE command_id=?`, commandID).Scan(&requesterScope); err != nil {
		return AbandonServiceCommandResult{}, err
	}
	if role != CallerOperator && requesterScope != scope {
		return AbandonServiceCommandResult{}, ErrServiceCommandForbidden
	}
	if command.Revision != req.ExpectedRevision {
		return AbandonServiceCommandResult{}, ErrServiceCommandRevisionConflict
	}
	if repository.draining {
		return AbandonServiceCommandResult{}, ErrEnablementDraining
	}
	out := AbandonServiceCommandResult{Command: command}
	switch command.State {
	case ServiceCommandSucceeded, ServiceCommandFailed, ServiceCommandCancelled:
		out.Abandon.Outcome = "not_applicable"
	case ServiceCommandForced:
		if err := tx.QueryRowContext(ctx, `SELECT control_id FROM service_command_abandon_controls WHERE command_id=?`, commandID).Scan(&out.Abandon.ControlID); err != nil {
			return AbandonServiceCommandResult{}, ErrServiceCommandStateConflict
		}
		out.Abandon.Outcome = "already_forced"
		out.Abandon.Cleanup = "pending"
	case ServiceCommandAccepted, ServiceCommandDispatched, ServiceCommandCancelling, ServiceCommandOutcomeUnknown:
		targetEffectEpoch := command.EffectEpoch
		target, err := resolveAbandonTarget(ctx, tx, command)
		if err != nil {
			return out, err
		}
		controlID, err := identity.GenerateFrom("ctl", repository.entropy)
		if err != nil {
			return out, err
		}
		terminalSummary := "request abandoned; native work may still be running"
		_, err = tx.ExecContext(ctx, `UPDATE plugin_service_commands SET state='forced',revision=revision+1,effect_epoch=effect_epoch+1,effect_cutoff_reason='abandoned',updated_at_us=max(updated_at_us,?),terminal_at_us=max(created_at_us,?),terminal_code='abandoned',terminal_summary=?,result_json=NULL,reporting_session_id=NULL WHERE command_id=? AND revision=?`, now.UnixMicro(), now.UnixMicro(), terminalSummary, commandID, req.ExpectedRevision)
		if err != nil {
			return out, fmt.Errorf("force service command: %w", err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO service_command_abandon_controls(control_id,command_id,service_id,binding_id,member_id,member_epoch,owner_acquisition_id,target_effect_epoch,hold_id,created_at_us) VALUES(?,?,?,?,?,?,?,?,'ctl:'||?,?)`, controlID, commandID, command.ServiceID, nullableString(target.bindingID), nullableString(target.memberID), nullableInt64(target.memberEpoch), nullableString(target.ownerAcquisitionID), targetEffectEpoch, controlID, now.UnixMicro())
		if err != nil {
			return out, fmt.Errorf("insert abandon control: %w", err)
		}
		out.Command, _, err = readServiceCommandByID(ctx, tx, commandID)
		if err != nil {
			return out, err
		}
		out.Abandon = ServiceCommandAbandon{ControlID: controlID, Outcome: "forced", Cleanup: "pending"}
		if _, err := repository.appendServiceCommandEvent(ctx, tx, actorEvent(role, memberID), out.Command, "service.command.forced", now); err != nil {
			return out, err
		}
	default:
		return out, ErrServiceCommandStateConflict
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return out, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO service_command_abandon_admissions(actor_scope,command_id,idempotency_key,request_digest_sha256,result_json,created_at_us) VALUES(?,?,?,?,?,?)`, scope, commandID, req.IdempotencyKey, digest[:], string(encoded), now.UnixMicro())
	if err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("commit service command abandon: %w", err)
	}
	repository.notifyCommandEventCommitted()
	return out, nil
}

func nullableString(value sql.NullString) any {
	if value.Valid {
		return value.String
	}
	return nil
}
func nullableInt64(value sql.NullInt64) any {
	if value.Valid {
		return value.Int64
	}
	return nil
}

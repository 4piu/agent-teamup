package plugins

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/internal/identity"
)

type CancelObligation struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	HoldID   string `json:"hold_id"`
}
type RecordServiceCommandCancelRequest struct {
	CancelCommandID   string            `json:"cancel_command_id"`
	Decision          string            `json:"decision"`
	TargetEffectEpoch int64             `json:"target_effect_epoch"`
	Obligation        *CancelObligation `json:"obligation"`
}
type RecordServiceCommandCancelResult struct {
	TargetCommandID string `json:"target_command_id"`
	CancelCommandID string `json:"cancel_command_id"`
	Decision        string `json:"decision"`
	TargetFinal     string `json:"target_final"`
	Replayed        bool   `json:"replayed"`
}

func (repository *ProjectRepository) RecordServiceCommandCancel(ctx context.Context, serviceID, serviceSessionID, targetID string, req RecordServiceCommandCancelRequest) (RecordServiceCommandCancelResult, error) {
	if identity.Validate(targetID, "cmd") != nil || identity.Validate(req.CancelCommandID, "cmd") != nil || req.TargetEffectEpoch < 1 || (req.Decision != "admitted" && req.Decision != "not_applicable") || (req.Decision == "admitted") != (req.Obligation != nil) || (req.Obligation != nil && (req.Obligation.ID == "" || req.Obligation.Revision < 1 || req.Obligation.HoldID == "")) {
		return RecordServiceCommandCancelResult{}, ErrServiceCommandInvalid
	}
	body, _ := json.Marshal(req)
	digest := sha256.Sum256(body)
	repository.mu.Lock()
	defer repository.mu.Unlock()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return RecordServiceCommandCancelResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	var stored []byte
	var resultJSON string
	err = tx.QueryRowContext(ctx, `SELECT request_digest_sha256,result_json FROM service_command_cancel_records WHERE cancel_command_id=?`, req.CancelCommandID).Scan(&stored, &resultJSON)
	if err == nil {
		if string(stored) != string(digest[:]) {
			return RecordServiceCommandCancelResult{}, ErrServiceCommandIdempotencyConflict
		}
		var out RecordServiceCommandCancelResult
		if err := json.Unmarshal([]byte(resultJSON), &out); err != nil {
			return out, err
		}
		out.Replayed = true
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return RecordServiceCommandCancelResult{}, err
	}
	target, _, err := readServiceCommandByID(ctx, tx, targetID)
	if err != nil {
		return RecordServiceCommandCancelResult{}, err
	}
	cancel, _, err := readServiceCommandByID(ctx, tx, req.CancelCommandID)
	if err != nil {
		return RecordServiceCommandCancelResult{}, err
	}
	if target.ServiceID != serviceID || cancel.ServiceID != serviceID {
		return RecordServiceCommandCancelResult{}, ErrServiceCommandForbidden
	}
	if cancel.OperationID != "worker.cancel" || (cancel.State != ServiceCommandDispatched && cancel.State != ServiceCommandOutcomeUnknown) {
		return RecordServiceCommandCancelResult{}, ErrServiceCommandStateConflict
	}
	var cancelInput struct {
		BindingID string `json:"binding_id"`
		CommandID string `json:"command_id"`
	}
	if target.OperationID != "worker.spawn" || json.Unmarshal(cancel.Arguments, &cancelInput) != nil || cancelInput.CommandID != targetID || cancelInput.BindingID == "" {
		return RecordServiceCommandCancelResult{}, ErrServiceCommandStateConflict
	}
	var targetBinding string
	if err := tx.QueryRowContext(ctx, `SELECT binding_id FROM worker_bindings WHERE service_id=? AND command_id=?`, serviceID, targetID).Scan(&targetBinding); err != nil || targetBinding != cancelInput.BindingID {
		return RecordServiceCommandCancelResult{}, ErrServiceCommandStateConflict
	}
	if target.EffectEpoch != req.TargetEffectEpoch {
		return RecordServiceCommandCancelResult{}, ErrServiceCommandRevisionConflict
	}
	if req.Obligation != nil {
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM service_work_holds WHERE service_id=? AND hold_id=? AND released_at_us IS NULL)`, serviceID, req.Obligation.HoldID).Scan(&held); err != nil {
			return RecordServiceCommandCancelResult{}, err
		}
		if !held {
			return RecordServiceCommandCancelResult{}, ErrServiceCommandStateConflict
		}
	}
	out := RecordServiceCommandCancelResult{TargetCommandID: targetID, CancelCommandID: req.CancelCommandID, Decision: req.Decision, TargetFinal: string(target.State)}
	now := repository.now().UTC().UnixMicro()
	if req.Decision == "admitted" && target.State != ServiceCommandForced && target.State != ServiceCommandSucceeded && target.State != ServiceCommandFailed && target.State != ServiceCommandCancelled {
		_, err = tx.ExecContext(ctx, `UPDATE plugin_service_commands SET state='cancelling',revision=revision+1,effect_epoch=effect_epoch+1,effect_cutoff_reason='cancel',updated_at_us=max(updated_at_us,?) WHERE command_id=?`, now, targetID)
		if err != nil {
			return out, err
		}
		out.TargetFinal = "cancelling"
		target, _, err = readServiceCommandByID(ctx, tx, targetID)
		if err != nil {
			return out, err
		}
		if err := repository.appendServiceCommandEvent(ctx, tx, systemCommandEvent(), target, "service.command.cancelling", target.UpdatedAt); err != nil {
			return out, err
		}
	}
	cancelResult, _ := json.Marshal(map[string]any{"decision": req.Decision, "target_command_id": targetID, "target_final": out.TargetFinal})
	_, err = tx.ExecContext(ctx, `UPDATE plugin_service_commands SET state='succeeded',revision=revision+1,updated_at_us=max(updated_at_us,?),terminal_at_us=max(updated_at_us,?),terminal_code='succeeded',terminal_summary='cancel decision recorded',result_json=?,reporting_session_id=? WHERE command_id=?`, now, now, string(cancelResult), serviceSessionID, req.CancelCommandID)
	if err != nil {
		return out, err
	}
	cancel, _, err = readServiceCommandByID(ctx, tx, req.CancelCommandID)
	if err != nil {
		return out, err
	}
	if err := repository.appendServiceCommandEvent(ctx, tx, systemCommandEvent(), cancel, "service.command.succeeded", cancel.UpdatedAt); err != nil {
		return out, err
	}
	encoded, _ := json.Marshal(out)
	var oid, hold any
	var orev any
	if req.Obligation != nil {
		oid, orev, hold = req.Obligation.ID, req.Obligation.Revision, req.Obligation.HoldID
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO service_command_cancel_records(cancel_command_id,target_command_id,service_id,request_digest_sha256,decision,target_effect_epoch,obligation_id,obligation_revision,hold_id,target_final,result_json,created_at_us) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, req.CancelCommandID, targetID, serviceID, digest[:], req.Decision, req.TargetEffectEpoch, oid, orev, hold, out.TargetFinal, string(encoded), now)
	if err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	repository.notifyCommandEventCommitted()
	return out, nil
}

package plugins

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/session"
)

func (repository *ProjectRepository) ReportServiceCommandEvidence(ctx context.Context, credential session.Credential, commandID string, request ReportServiceCommandRequest) (ServiceCommandReportResult, error) {
	if validateIdempotencyKey(request.ReportKey) != nil || (request.Kind != "ordinary" && request.Kind != "reconciliation" && request.Kind != "cancellation") {
		return ServiceCommandReportResult{}, ErrServiceCommandInvalid
	}
	if request.Kind == "cancellation" {
		if request.EffectAuthority == nil || request.Outcome != ServiceCommandCancelled || request.Obligation == nil || request.Obligation.ID == "" || request.Obligation.Revision < 1 || request.Obligation.HoldID == "" {
			return ServiceCommandReportResult{}, ErrServiceCommandInvalid
		}
	} else if request.Obligation != nil || request.Outcome == ServiceCommandCancelled {
		return ServiceCommandReportResult{}, ErrServiceCommandInvalid
	}
	prepared, err := prepareServiceCommandResult(request)
	if err != nil {
		return ServiceCommandReportResult{}, err
	}
	body, err := json.Marshal(request)
	if err != nil {
		return ServiceCommandReportResult{}, err
	}
	digest := sha256.Sum256(body)
	authenticated, _, err := repository.authenticateService(ctx, credential, true, false)
	if err != nil {
		return ServiceCommandReportResult{}, err
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return ServiceCommandReportResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := verifyCurrentServiceSession(ctx, tx, repository.serverInstanceID, authenticated, now); err != nil {
		return ServiceCommandReportResult{}, err
	}
	command, resultSchema, err := readServiceCommandByID(ctx, tx, commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return ServiceCommandReportResult{}, ErrServiceCommandNotFound
	}
	if err != nil {
		return ServiceCommandReportResult{}, err
	}
	if command.ServiceID != authenticated.ServiceID {
		return ServiceCommandReportResult{}, ErrServiceCommandForbidden
	}
	out := ServiceCommandReportResult{Command: command, Report: ServiceCommandReportReceipt{ReportKey: request.ReportKey}}
	var stored []byte
	var application string
	err = tx.QueryRowContext(ctx, `SELECT request_digest_sha256,application FROM service_command_report_ledger WHERE command_id=? AND report_key=?`, commandID, request.ReportKey).Scan(&stored, &application)
	if err == nil {
		if string(stored) != string(digest[:]) {
			return out, ErrServiceCommandIdempotencyConflict
		}
		out.Report.Application = application
		out.Report.Replayed = true
		if application == "conflict_recorded" {
			return out, ErrServiceCommandStateConflict
		}
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	effectful := command.OperationID == "worker.spawn" || command.OperationID == "worker.enroll" || command.OperationID == "controller.acquire" || command.OperationID == "worker.clear"
	if effectful && request.EffectAuthority == nil {
		return out, ErrServiceCommandInvalid
	}
	if command.State == ServiceCommandOutcomeUnknown && request.Kind != "reconciliation" && request.Kind != "cancellation" {
		return out, ErrServiceCommandStateConflict
	}
	if request.EffectAuthority != nil && (request.EffectAuthority.CommandID != commandID || request.EffectAuthority.Epoch < 1 || request.EffectAuthority.Epoch > command.EffectEpoch) {
		return out, ErrServiceCommandStateConflict
	}
	application = "applied"
	conflict := false
	apply := false
	if request.Kind == "cancellation" {
		var matched bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM service_command_cancel_records WHERE target_command_id=? AND service_id=? AND decision='admitted' AND target_effect_epoch=? AND obligation_id=? AND obligation_revision=? AND hold_id=?)`, commandID, authenticated.ServiceID, request.EffectAuthority.Epoch, request.Obligation.ID, request.Obligation.Revision, request.Obligation.HoldID).Scan(&matched)
		if err != nil {
			return out, err
		}
		if !matched {
			return out, ErrServiceCommandStateConflict
		}
		switch {
		case command.State == ServiceCommandCancelling || (command.State == ServiceCommandOutcomeUnknown && command.EffectCutoffReason == "cancel"):
			apply = true
		case command.State == ServiceCommandForced:
			application = "late_evidence"
		case command.State == ServiceCommandCancelled:
			application = "duplicate"
		default:
			return out, ErrServiceCommandStateConflict
		}
	} else if command.State == ServiceCommandForced || command.State == ServiceCommandCancelled || command.EffectCutoffReason != "" {
		application = "late_evidence"
	} else if command.State == ServiceCommandSucceeded || command.State == ServiceCommandFailed {
		if terminalReportMatches(command, request, prepared) {
			application = "duplicate"
		} else {
			application = "conflict_recorded"
			conflict = true
		}
	} else if command.State == ServiceCommandOutcomeUnknown && request.Outcome == ServiceCommandOutcomeUnknown {
		application = "duplicate"
	} else {
		if command.State != ServiceCommandDispatched && command.State != ServiceCommandOutcomeUnknown {
			return out, ErrServiceCommandStateConflict
		}
		if request.Kind == "ordinary" && command.State == ServiceCommandDispatched && command.ServiceSessionID != authenticated.Session.ID {
			return out, ErrServiceCommandStateConflict
		}
		if request.Outcome == ServiceCommandSucceeded {
			_, validator, e := compileSchema(resultSchema)
			if e != nil {
				return out, e
			}
			if e = validator.Validate(prepared.value); e != nil {
				return out, fmt.Errorf("%w: result does not match captured schema: %v", ErrServiceCommandInvalid, e)
			}
		}
		apply = true
	}
	if apply {
		code, summary := "succeeded", "service reported success"
		var resultJSON any = string(prepared.canonical)
		var reporting any = authenticated.Session.ID
		if request.Outcome == ServiceCommandCancelled {
			code, summary, resultJSON = "cancelled", "native cancellation proved", nil
		} else if request.Outcome != ServiceCommandSucceeded {
			code, summary, resultJSON = request.FailureCode, request.FailureSummary, nil
		}
		if request.Outcome == ServiceCommandOutcomeUnknown {
			reporting = nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE plugin_service_commands SET state=?,revision=revision+1,updated_at_us=max(?,updated_at_us),terminal_at_us=max(?,updated_at_us),terminal_code=?,terminal_summary=?,result_json=?,reporting_session_id=? WHERE command_id=?`, request.Outcome, now.UnixMicro(), now.UnixMicro(), code, summary, resultJSON, reporting, commandID)
		if err != nil {
			return out, err
		}
		out.Command, _, err = readServiceCommandByID(ctx, tx, commandID)
		if err != nil {
			return out, err
		}
		if _, err := repository.appendServiceCommandEvent(ctx, tx, systemCommandEvent(), out.Command, "service.command."+string(out.Command.State), out.Command.UpdatedAt); err != nil {
			return out, err
		}
	}
	epoch := any(nil)
	if request.EffectAuthority != nil {
		epoch = request.EffectAuthority.Epoch
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO service_command_report_ledger(command_id,report_key,service_id,service_session_id,request_digest_sha256,effect_epoch,kind,body_json,application,received_at_us) VALUES(?,?,?,?,?,?,?,?,?,?)`, commandID, request.ReportKey, authenticated.ServiceID, authenticated.Session.ID, digest[:], epoch, request.Kind, string(body), application, now.UnixMicro())
	if err != nil {
		return out, err
	}
	out.Report.Application = application
	if err := tx.Commit(); err != nil {
		return out, err
	}
	repository.notifyCommandEventCommitted()
	if conflict {
		return out, ErrServiceCommandStateConflict
	}
	return out, nil
}

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// ErrCutOff refuses an ordinary effect of a command whose authority a cancel,
// remove, dismissal or abandon has cut off.
var ErrCutOff = errors.New("the command's authority was cut off by a cleanup control")

// ControlRequest admits a cancel (binding scope, an unfinished spawn) or an
// abandon (operation scope, consumed from the core outbox).
type ControlRequest struct {
	ControlID, Source string // cancel or abandon
	BindingID         string // required for cancel; optional for abandon
	TargetCommandID   string
	OperationVersion  int
	Options           json.RawMessage
}

// AdmitControl admits a cancel or abandon in one transaction: replay first
// (same digest returns the stored decision; a different one conflicts); a
// cancel whose spawn is already terminal here is not_applicable, with no
// epoch change; otherwise the scope's epoch advances and every creator the
// cutoff covers is linked to revision 1. Native cancellation and process
// stopping happen only after this commit.
func (s *Store) AdmitControl(ctx context.Context, request ControlRequest) (BindingControl, string, bool, error) {
	scope := "binding"
	switch {
	case request.Source == "abandon":
		scope = "operation"
	case request.Source == "cancel" && request.BindingID != "":
	default:
		return BindingControl{}, "", false, errInvalidControl
	}
	if !validText(request.ControlID, 128) || !validText(request.TargetCommandID, 128) || request.OperationVersion < 1 || !json.Valid(request.Options) {
		return BindingControl{}, "", false, errInvalidControl
	}
	digest, err := controlRequestDigest(request.Source, scope, request.BindingID, request.TargetCommandID, request.OperationVersion, request.Options)
	if err != nil {
		return BindingControl{}, "", false, errInvalidControl
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BindingControl{}, "", false, err
	}
	defer tx.Rollback()
	if existing, found, err := bindingControlTx(ctx, tx, request.ControlID); err != nil {
		return BindingControl{}, "", false, err
	} else if found {
		if existing.RequestDigest != digest {
			return BindingControl{}, "", false, ErrCommandConflict
		}
		decision, err := controlDecisionTx(ctx, tx, request.ControlID, existing.Revision)
		return existing, decision, true, err
	}
	journal, found, err := getJournalTx(ctx, tx, request.TargetCommandID)
	if err != nil {
		return BindingControl{}, "", false, err
	}
	if request.Source == "cancel" && (!found || journal.Operation != "worker.spawn" || journal.BindingID != request.BindingID) {
		return BindingControl{}, "", false, ErrNotFound
	}
	bindingID := request.BindingID
	if bindingID == "" && found {
		bindingID = journal.BindingID
	}
	decision := "admitted"
	proved := false
	if request.Source == "cancel" && found {
		if proved, err = provedLocallyTx(ctx, tx, request.TargetCommandID); err != nil {
			return BindingControl{}, "", false, err
		}
	}
	if request.Source == "cancel" && (journal.Terminal == "succeeded" || journal.Terminal == "failed" || proved) {
		// A spawn that already succeeded or definitely failed here keeps its
		// result, even if its report is still pending; so does one whose
		// uncertain outcome a reconciliation proved before this cancel.
		decision = "not_applicable"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	state := "pending"
	if decision != "admitted" {
		state = "final"
	}
	var binding any
	if bindingID != "" {
		binding = bindingID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO binding_controls(control_id,source,scope,binding_id,target_command_id,operation_version,request_digest,options_json,hold_id,received_at,state,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, request.ControlID, request.Source, scope, binding, request.TargetCommandID, request.OperationVersion, digest,
		string(request.Options), ControlHoldID(request.ControlID), now, state, now); err != nil {
		return BindingControl{}, "", false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO obligation_results(control_id,revision,decision,decided_at) VALUES(?,1,?,?)`, request.ControlID, decision, now); err != nil {
		return BindingControl{}, "", false, err
	}
	if decision == "admitted" {
		if err := cutOffAndCaptureTx(ctx, tx, request.ControlID, scope, bindingID, request.TargetCommandID, found, now); err != nil {
			return BindingControl{}, "", false, err
		}
	}
	control, _, err := bindingControlTx(ctx, tx, request.ControlID)
	if err != nil {
		return BindingControl{}, "", false, err
	}
	return control, decision, false, tx.Commit()
}

func controlDecisionTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64) (string, error) {
	var decision string
	err := tx.QueryRowContext(ctx, `SELECT decision FROM obligation_results WHERE control_id=? AND revision=?`, controlID, revision).Scan(&decision)
	return decision, err
}

// cutOffAndCaptureTx advances the scope's epoch and links every creator the
// cutoff covers. Binding scope covers every unfinished command of the binding
// (recovery journals included) and its open creators; operation scope covers
// only the target command and the creators it made. An abandoned command's
// request outcome is forced: the core's forced commit came first.
func cutOffAndCaptureTx(ctx context.Context, tx *sql.Tx, controlID, scope, bindingID, targetCommandID string, targetKnown bool, now string) error {
	return captureTx(ctx, tx, controlID, scope, bindingID, targetCommandID, targetKnown, now, true)
}

// captureTx links the creators a control covers; with cut set it first
// fences the scope. A second control on an already fenced binding captures
// without moving the epoch again.
func captureTx(ctx context.Context, tx *sql.Tx, controlID, scope, bindingID, targetCommandID string, targetKnown bool, now string, cut bool) error {
	var commands []string
	if scope == "binding" && cut {
		// The binding is fenced for good at admission: removing, no desired
		// running, and tombstoned, so a new command can never capture the
		// new epoch and act on it.
		if _, err := tx.ExecContext(ctx, `UPDATE bindings SET binding_state='removing',desired_running=0,desired_source_acquisition_id=NULL,
 local_epoch=local_epoch+1,revision=revision+1,updated_at=? WHERE id=?`, now, bindingID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO binding_tombstones(binding_id,removed_at) VALUES(?,?)`, bindingID, now); err != nil {
			return err
		}
	}
	if scope == "binding" {
		rows, err := tx.QueryContext(ctx, `SELECT command_id FROM journals WHERE binding_id=? AND terminal NOT IN ('succeeded','failed') ORDER BY created_at,command_id`, bindingID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var command string
			if err := rows.Scan(&command); err != nil {
				rows.Close()
				return err
			}
			commands = append(commands, command)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	} else {
		if targetKnown {
			if _, err := tx.ExecContext(ctx, `UPDATE journals SET op_epoch=op_epoch+1,request_outcome='forced',updated_at=? WHERE command_id=?`, now, targetCommandID); err != nil {
				return err
			}
		}
		commands = []string{targetCommandID}
	}
	link := func(kind, identity, action string) error {
		resourceID, err := ensureResourceTx(ctx, tx, kind, identity)
		if err != nil {
			return err
		}
		return linkResourceTx(ctx, tx, controlID, 1, resourceID, action)
	}
	for _, command := range commands {
		if err := link(ResourceCapturedCreator, command, ActionSettle); err != nil {
			return err
		}
	}
	// Their reconciliation records end: the obligation owns them now.
	if err := supersedeReconciliationsTx(ctx, tx, commands, now); err != nil {
		return err
	}
	// Existing open creators, by binding (binding scope) or by command.
	filter, argument := `binding_id=?`, bindingID
	if scope == "operation" {
		filter, argument = `command_id=?`, targetCommandID
	}
	rows, err := tx.QueryContext(ctx, `SELECT 'launch_attempt',attempt_id FROM worker_launch_attempts WHERE `+filter+` AND state IN ('attempted','unresolved')
 UNION ALL SELECT 'reservation',command_id FROM binding_reservations WHERE `+filter+` AND state IN ('reserved','registered','launch_attempted','launch_unresolved')
 UNION ALL SELECT 'inspection',attempt_id FROM inspection_attempts WHERE `+filter+` AND state IN ('attempted','unresolved')`,
		argument, argument, argument)
	if err != nil {
		return err
	}
	type creator struct{ kind, identity string }
	var creators []creator
	for rows.Next() {
		var item creator
		if err := rows.Scan(&item.kind, &item.identity); err != nil {
			rows.Close()
			return err
		}
		creators = append(creators, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, item := range creators {
		if err := link(item.kind, item.identity, ActionSettle); err != nil {
			return err
		}
	}
	return nil
}

// CommandCutOff reports whether a command's authority was cut off: its
// binding's epoch moved past the one it captured, or its own operation epoch
// advanced (abandon). Every ordinary effect step checks this in its own
// transaction.
func (s *Store) CommandCutOff(ctx context.Context, commandID string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	err = requireUncutTx(ctx, tx, commandID)
	if errors.Is(err, ErrCutOff) {
		return true, nil
	}
	return false, err
}

// requireUncutTx returns ErrCutOff when the command's authority was cut off:
// an abandon names it (even one admitted before its journal existed), its
// operation epoch advanced, or its binding's epoch moved past the one it
// captured (journals migrated from v13 captured the epoch at migration).
func requireUncutTx(ctx context.Context, tx *sql.Tx, commandID string) error {
	if err := requireNotAbandonedTx(ctx, tx, commandID); err != nil {
		return err
	}
	var captured sql.NullInt64
	var current sql.NullInt64
	var operation int64
	err := tx.QueryRowContext(ctx, `SELECT j.captured_local_epoch,b.local_epoch,j.op_epoch FROM journals j LEFT JOIN bindings b ON b.id=j.binding_id WHERE j.command_id=?`,
		commandID).Scan(&captured, &current, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if operation != 0 || (captured.Valid && current.Valid && captured.Int64 != current.Int64) {
		return ErrCutOff
	}
	return nil
}

// requireNotAbandonedTx refuses any effect, including creating the journal or
// reservation, of a command an abandon already names.
func requireNotAbandonedTx(ctx context.Context, tx *sql.Tx, commandID string) error {
	var found int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM binding_controls WHERE source='abandon' AND target_command_id=? LIMIT 1`, commandID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrCutOff
}

type coreAuthorityKey struct{}

// WithCoreAuthority carries the core's effect epoch issued at a command's
// dispatch; the command's journal records it when it is created. It is
// request-scoped data of the dispatch, like the command's deadline.
func WithCoreAuthority(ctx context.Context, epoch int64) context.Context {
	return context.WithValue(ctx, coreAuthorityKey{}, epoch)
}

// coreAuthority is the epoch to record on a new journal, or NULL when the
// core issued none.
func coreAuthority(ctx context.Context) any {
	if epoch, ok := ctx.Value(coreAuthorityKey{}).(int64); ok && epoch > 0 {
		return epoch
	}
	return nil
}

// CoreAuthorityEpoch returns the core effect epoch a command's journal
// recorded at creation; found is false when the journal or the epoch is
// absent.
func (s *Store) CoreAuthorityEpoch(ctx context.Context, commandID string) (int64, bool, error) {
	var epoch sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT core_authority_epoch FROM journals WHERE command_id=?`, commandID).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return epoch.Int64, epoch.Valid, nil
}

// RecordRecoveryAuthority stores the effect epoch the core issued for an
// automatic-recovery creator on its journal. It is written once; a replay of
// the same epoch is unchanged and a different epoch is refused.
func (s *Store) RecordRecoveryAuthority(ctx context.Context, commandID string, epoch int64) error {
	if epoch < 1 {
		return errors.New("invalid recovery effect epoch")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE journals SET core_authority_epoch=? WHERE command_id=? AND origin='manager_recovery' AND (core_authority_epoch IS NULL OR core_authority_epoch=?)`,
		epoch, commandID, epoch)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrCommandConflict
	}
	return nil
}

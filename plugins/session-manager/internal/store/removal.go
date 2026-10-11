package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// BindingControl is one remove obligation for a worker binding, from a member
// dismissal (consumed from the core's control outbox) or an operator.
type BindingControl struct {
	ControlID, BindingID, Source string
	Options                      json.RawMessage
	CoreRetired                  bool
	State                        string // pending, proved or reported
	Result                       json.RawMessage
	ReceivedAt, UpdatedAt        time.Time
}

var errInvalidControl = errors.New("invalid binding control")

// AdmitRemoval records a remove obligation and fences its binding in one
// transaction: the first, manager-side boundary. From then on no ordinary
// operation, claim, recovery or completion makes the binding managed again.
// A replay of the same control returns the recorded row; a different binding,
// source or options under the same control ID is a conflict.
func (s *Store) AdmitRemoval(ctx context.Context, controlID, bindingID, source string, options json.RawMessage) (BindingControl, bool, error) {
	if !validText(controlID, 128) || !validText(bindingID, 128) || (source != "dismissal" && source != "operator") || !json.Valid(options) {
		return BindingControl{}, false, errInvalidControl
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BindingControl{}, false, err
	}
	defer tx.Rollback()
	existing, found, err := bindingControlTx(ctx, tx, controlID)
	if err != nil {
		return BindingControl{}, false, err
	}
	if found {
		if existing.BindingID != bindingID || existing.Source != source || !jsonEquivalent(existing.Options, options) {
			return BindingControl{}, false, ErrCommandConflict
		}
		return existing, true, nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO binding_controls(control_id,binding_id,source,options_json,received_at,state,updated_at) VALUES(?,?,?,?,?,'pending',?)`,
		controlID, bindingID, source, string(options), now, now); err != nil {
		return BindingControl{}, false, err
	}
	b, err := getBindingTx(ctx, tx, bindingID)
	switch {
	case errors.Is(err, ErrNotFound):
		// The core knows a binding this store never finished creating; the
		// control is still recorded and proved on its own.
	case err != nil:
		return BindingControl{}, false, err
	case !removalFenced(b):
		if _, err := tx.ExecContext(ctx, `UPDATE bindings SET binding_state='removing',desired_running=0,desired_source_acquisition_id=NULL,local_epoch=local_epoch+1,revision=revision+1,updated_at=? WHERE id=?`, now, bindingID); err != nil {
			return BindingControl{}, false, err
		}
	}
	control, _, err := bindingControlTx(ctx, tx, controlID)
	if err != nil {
		return BindingControl{}, false, err
	}
	return control, false, tx.Commit()
}

// MarkControlCoreRetired records the second, core-side boundary: the core has
// committed the binding's retirement. It is idempotent.
func (s *Store) MarkControlCoreRetired(ctx context.Context, controlID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE binding_controls SET core_retired=1,updated_at=? WHERE control_id=?`,
		time.Now().UTC().Format(time.RFC3339Nano), controlID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

// FinishRemoval records a proved removal: the binding becomes removed and is
// tombstoned, and the control keeps its result. The caller has proved the
// cleanup; the store refuses while an operation is still in flight or before
// the core-side fence. Repeating the same result is idempotent.
func (s *Store) FinishRemoval(ctx context.Context, controlID string, result json.RawMessage) (BindingControl, error) {
	if !json.Valid(result) {
		return BindingControl{}, errInvalidControl
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BindingControl{}, err
	}
	defer tx.Rollback()
	control, found, err := bindingControlTx(ctx, tx, controlID)
	if err != nil {
		return BindingControl{}, err
	}
	if !found {
		return BindingControl{}, ErrNotFound
	}
	if control.State != "pending" {
		if jsonEquivalent(control.Result, result) {
			return control, nil
		}
		return BindingControl{}, ErrCommandConflict
	}
	if !control.CoreRetired {
		return BindingControl{}, ErrUnsafeState
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	b, err := getBindingTx(ctx, tx, control.BindingID)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return BindingControl{}, err
	case b.ActiveCommandID != "":
		return BindingControl{}, ErrReserved
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE bindings SET binding_state='removed',desired_running=0,desired_source_acquisition_id=NULL,revision=revision+1,updated_at=? WHERE id=?`, now, control.BindingID); err != nil {
			return BindingControl{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO binding_tombstones(binding_id,removed_at) VALUES(?,?)`, control.BindingID, now); err != nil {
		return BindingControl{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE binding_controls SET state='proved',result_json=?,updated_at=? WHERE control_id=?`, string(result), now, controlID); err != nil {
		return BindingControl{}, err
	}
	control, _, err = bindingControlTx(ctx, tx, controlID)
	if err != nil {
		return BindingControl{}, err
	}
	return control, tx.Commit()
}

// MarkControlReported records that the core accepted the control's result.
func (s *Store) MarkControlReported(ctx context.Context, controlID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE binding_controls SET state='reported',updated_at=? WHERE control_id=? AND state IN ('proved','reported')`,
		time.Now().UTC().Format(time.RFC3339Nano), controlID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrUnsafeState
	}
	return nil
}

// OpenBindingControls lists controls not yet reported, oldest first.
func (s *Store) OpenBindingControls(ctx context.Context) ([]BindingControl, error) {
	rows, err := s.db.QueryContext(ctx, bindingControlSelect+` WHERE state != 'reported' ORDER BY received_at,control_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var controls []BindingControl
	for rows.Next() {
		control, err := scanBindingControl(rows)
		if err != nil {
			return nil, err
		}
		controls = append(controls, control)
	}
	return controls, rows.Err()
}

// BindingControl returns one control by ID.
func (s *Store) BindingControl(ctx context.Context, controlID string) (BindingControl, bool, error) {
	return bindingControlTx(ctx, s.db, controlID)
}

// BindingTombstoned reports whether a binding was removed.
func (s *Store) BindingTombstoned(ctx context.Context, bindingID string) (bool, error) {
	return bindingTombstonedTx(ctx, s.db, bindingID)
}

func bindingTombstonedTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, bindingID string) (bool, error) {
	var found int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM binding_tombstones WHERE binding_id=?`, bindingID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

const bindingControlSelect = `SELECT control_id,binding_id,source,options_json,core_retired,state,result_json,received_at,updated_at FROM binding_controls`

func bindingControlTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, controlID string) (BindingControl, bool, error) {
	control, err := scanBindingControl(q.QueryRowContext(ctx, bindingControlSelect+` WHERE control_id=?`, controlID))
	if errors.Is(err, sql.ErrNoRows) {
		return BindingControl{}, false, nil
	}
	return control, err == nil, err
}

func scanBindingControl(row interface{ Scan(...any) error }) (BindingControl, error) {
	var c BindingControl
	var options string
	var result sql.NullString
	var received, updated string
	if err := row.Scan(&c.ControlID, &c.BindingID, &c.Source, &options, &c.CoreRetired, &c.State, &result, &received, &updated); err != nil {
		return BindingControl{}, err
	}
	c.Options = json.RawMessage(options)
	if result.Valid {
		c.Result = bytes.Clone([]byte(result.String))
	}
	var err error
	if c.ReceivedAt, err = time.Parse(time.RFC3339Nano, received); err != nil {
		return BindingControl{}, err
	}
	if c.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return BindingControl{}, err
	}
	return c, nil
}

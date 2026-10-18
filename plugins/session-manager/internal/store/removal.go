package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// BindingControl is one cleanup obligation: a member dismissal (consumed
// from the core's control outbox), an operator remove, a spawn cancel
// (binding scope) or an abandon (operation scope). Result and Outcome are
// those of its current revision.
type BindingControl struct {
	ControlID, BindingID, Source string
	Scope, TargetCommandID       string
	OperationVersion             int
	RequestDigest, HoldID        string
	Options                      json.RawMessage
	Revision                     int64
	CoreRetired                  bool
	// Decision is the current revision's admission decision (admitted or
	// not_applicable); DecisionReported is set once the core acknowledged a
	// cancel's decision (record-cancel), and the hold is never released
	// before it.
	Decision         string
	DecisionReported bool
	State            string // pending, final, reported or released
	Outcome          string // cleaned or partial once final
	Result           json.RawMessage
	// PendingReason says why a pending control cannot advance yet.
	PendingReason         string
	ReceivedAt, UpdatedAt time.Time
}

// controlRequestDigest is the canonical digest of a control's request, which
// separates an exact replay from a conflicting reuse of its control ID.
func controlRequestDigest(source, scope, bindingID, targetCommandID string, version int, options json.RawMessage) (string, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, options); err != nil {
		return "", err
	}
	encoded, err := json.Marshal([]any{source, scope, bindingID, targetCommandID, version, json.RawMessage(compact.Bytes())})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

var errInvalidControl = errors.New("invalid binding control")

// AdmitRemoval records a remove obligation and fences its binding in one
// transaction: the first, manager-side boundary. From then on no ordinary
// operation, claim, recovery or completion makes the binding managed again.
// A replay of the same control returns the recorded row; a different binding,
// source or options under the same control ID is a conflict. An operator
// remove passes its expected binding revision, compared here, in the same
// transaction as the fence; a dismissal passes nil and needs none.
func (s *Store) AdmitRemoval(ctx context.Context, controlID, bindingID, source string, options json.RawMessage, expectedRevision *int64) (BindingControl, bool, error) {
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
		if existing.BindingID != bindingID || existing.Source != source || existing.Scope != "binding" || !jsonEquivalent(existing.Options, options) {
			return BindingControl{}, false, ErrCommandConflict
		}
		return existing, true, nil
	}
	if expectedRevision != nil {
		b, err := getBindingTx(ctx, tx, bindingID)
		if err != nil {
			return BindingControl{}, false, err
		}
		if b.Revision != *expectedRevision {
			return BindingControl{}, false, ErrRevision
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	digest, err := controlRequestDigest(source, "binding", bindingID, "", 1, options)
	if err != nil {
		return BindingControl{}, false, errInvalidControl
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO binding_controls(control_id,source,scope,binding_id,operation_version,request_digest,options_json,hold_id,received_at,state,updated_at)
 VALUES(?,?,'binding',?,1,?,?,?,?,'pending',?)`, controlID, source, bindingID, digest, string(options), ControlHoldID(controlID), now, now); err != nil {
		return BindingControl{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO obligation_results(control_id,revision,decision,decided_at) VALUES(?,1,'admitted',?)`, controlID, now); err != nil {
		return BindingControl{}, false, err
	}
	b, err := getBindingTx(ctx, tx, bindingID)
	switch {
	case errors.Is(err, ErrNotFound):
		// The core knows a binding this store never finished creating; the
		// control is still recorded and proved on its own.
	case err != nil:
		return BindingControl{}, false, err
	default:
		// Binding scope fences for good at admission (P3b manager wire §4) and
		// captures every unfinished command and open creator; a binding an
		// earlier control already fenced is captured without a second cutoff.
		if err := captureTx(ctx, tx, controlID, "binding", bindingID, "", false, now, !removalFenced(b)); err != nil {
			return BindingControl{}, false, err
		}
		// The conversation's disposition is linked and, for archive or
		// delete, claimed in this same transaction (B4).
		if err := linkConversationTx(ctx, tx, b, controlID, 1, RequestedConversation(options), nil, s.dispositionSupported, now); err != nil {
			return BindingControl{}, false, err
		}
		// A direct message still waiting for this worker will never be sent.
		if err := s.cancelPendingForBindingTx(ctx, tx, bindingID); err != nil {
			return BindingControl{}, false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO binding_tombstones(binding_id,removed_at) VALUES(?,?)`, bindingID, now); err != nil {
		return BindingControl{}, false, err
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

// FinishRemoval records a final removal: the binding becomes removed and is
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
	if control.Scope != "binding" {
		// An abandon never removes its binding; FinalizeObligation ends it.
		return BindingControl{}, ErrPhase
	}
	if !control.CoreRetired {
		return BindingControl{}, ErrUnsafeState
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	b, err := getBindingTx(ctx, tx, control.BindingID)
	known := err == nil
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return BindingControl{}, err
	case b.ActiveCommandID != "" && !closedLinkTx(ctx, tx, controlID, control.Revision, ResourceCapturedCreator, b.ActiveCommandID):
		return BindingControl{}, ErrReserved
	default:
		// The proof's creator snapshot is rechecked under this transaction:
		// a creator that is still open was not accounted for, unless an
		// operator closed its link as unresolved (D9).
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM worker_launch_attempts a WHERE a.binding_id=?1 AND a.state IN ('attempted','unresolved')
   AND NOT EXISTS (SELECT 1 FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
     WHERE l.control_id=?2 AND l.revision=?3 AND l.disposition='unresolved_by_operator' AND r.kind='launch_attempt' AND r.identity=a.attempt_id))
 + (SELECT count(*) FROM binding_reservations v WHERE v.binding_id=?1 AND v.state IN ('reserved','registered','launch_attempted','launch_unresolved')
   AND NOT EXISTS (SELECT 1 FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
     WHERE l.control_id=?2 AND l.revision=?3 AND l.disposition='unresolved_by_operator' AND r.kind='reservation' AND r.identity=v.command_id))`,
			control.BindingID, controlID, control.Revision).Scan(&open); err != nil {
			return BindingControl{}, err
		}
		if open != 0 {
			return BindingControl{}, ErrReserved
		}
	}
	// Every linked creator must be settled by its own record, never by the
	// removal's say-so: a command whose flight ended, an attempt or
	// reservation no longer open.
	if err := settleRecordedCreatorsTx(ctx, tx, controlID, control.Revision); err != nil {
		return BindingControl{}, err
	}
	// A late native handle the revision covers is kept, fenced.
	if err := retainLateHandlesTx(ctx, tx, controlID, control.Revision, now); err != nil {
		return BindingControl{}, err
	}
	// A kept conversation is released by the exact handback the caller
	// proved: the retain link is satisfied, the ownership released, and the
	// fence cleared only if nothing else holds the conversation.
	if known {
		if err := releaseKeptTx(ctx, tx, b, controlID, control.Revision, now); err != nil {
			return BindingControl{}, err
		}
		if err := releaseRemovedOwnershipTx(ctx, tx, b, controlID, control.Revision, now); err != nil {
			return BindingControl{}, err
		}
	}
	var pendingLinks int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM obligation_links WHERE control_id=? AND revision=? AND disposition='pending'`,
		controlID, control.Revision).Scan(&pendingLinks); err != nil {
		return BindingControl{}, err
	}
	if pendingLinks != 0 {
		return BindingControl{}, ErrCleanupPending
	}
	if known {
		if _, err := tx.ExecContext(ctx, `UPDATE bindings SET binding_state='removed',desired_running=0,desired_source_acquisition_id=NULL,revision=revision+1,updated_at=? WHERE id=?`, now, control.BindingID); err != nil {
			return BindingControl{}, err
		}
		// A removed worker's turn records go with it.
		if err := deleteWorkerTurnsTx(ctx, tx, control.BindingID); err != nil {
			return BindingControl{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO binding_tombstones(binding_id,removed_at) VALUES(?,?)`, control.BindingID, now); err != nil {
		return BindingControl{}, err
	}
	var summary struct {
		Deletion string `json:"deletion"`
	}
	// A requested effect that cannot be performed, or a D9-closed link, ends
	// the revision partial.
	unsupported := json.Unmarshal(result, &summary) == nil && summary.Deletion == "unsupported"
	outcome, err := revisionOutcomeTx(ctx, tx, controlID, control.Revision, unsupported)
	if err != nil {
		return BindingControl{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE obligation_results SET outcome=?,result_json=?,finalized_at=? WHERE control_id=? AND revision=? AND outcome IS NULL`,
		outcome, string(result), now, controlID, control.Revision); err != nil {
		return BindingControl{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE binding_controls SET state='final',pending_reason=NULL,updated_at=? WHERE control_id=?`, now, controlID); err != nil {
		return BindingControl{}, err
	}
	// A conversation this revision alone still held becomes adoptable.
	if err := reevaluateRevisionFencesTx(ctx, tx, controlID, control.Revision); err != nil {
		return BindingControl{}, err
	}
	control, _, err = bindingControlTx(ctx, tx, controlID)
	if err != nil {
		return BindingControl{}, err
	}
	return control, tx.Commit()
}

// maxPendingReason is the published worker.inspect bound for pending_reason.
const maxPendingReason = 1024

// RecordRemovalPending records why an open control cannot advance yet. An
// unchanged reason is not rewritten; an empty reason clears it. A longer
// reason is cut to the published bound on a UTF-8 boundary.
func (s *Store) RecordRemovalPending(ctx context.Context, controlID, reason string) error {
	if len(reason) > maxPendingReason {
		cut := maxPendingReason
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = reason[:cut]
	}
	var value any
	if reason != "" {
		value = reason
	}
	_, err := s.db.ExecContext(ctx, `UPDATE binding_controls SET pending_reason=?,updated_at=? WHERE control_id=? AND state!='released' AND pending_reason IS NOT ?`,
		value, time.Now().UTC().Format(time.RFC3339Nano), controlID, value)
	return err
}

// MarkControlReported records that the core accepted the control's result.
func (s *Store) MarkControlReported(ctx context.Context, controlID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE binding_controls SET state='reported',pending_reason=NULL,updated_at=? WHERE control_id=? AND state IN ('final','reported')`,
		time.Now().UTC().Format(time.RFC3339Nano), controlID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrUnsafeState
	}
	return nil
}

// MarkControlReleased closes a reported control once the core acknowledged
// the exact release of its hold.
func (s *Store) MarkControlReleased(ctx context.Context, controlID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE binding_controls SET state='released',pending_reason=NULL,updated_at=? WHERE control_id=? AND state IN ('reported','released')`,
		time.Now().UTC().Format(time.RFC3339Nano), controlID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrUnsafeState
	}
	return nil
}

// OpenBindingControls lists controls not yet released, oldest first.
func (s *Store) OpenBindingControls(ctx context.Context) ([]BindingControl, error) {
	rows, err := s.db.QueryContext(ctx, bindingControlSelect+` WHERE c.state != 'released' ORDER BY c.received_at,c.control_id`)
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

const bindingControlSelect = `SELECT c.control_id,c.binding_id,c.source,c.scope,c.target_command_id,c.operation_version,c.request_digest,c.hold_id,c.options_json,
 c.current_revision,c.core_retired,c.state,r.outcome,r.result_json,c.pending_reason,c.received_at,c.updated_at,c.decision_reported,r.decision
 FROM binding_controls c JOIN obligation_results r ON r.control_id=c.control_id AND r.revision=c.current_revision`

func bindingControlTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, controlID string) (BindingControl, bool, error) {
	control, err := scanBindingControl(q.QueryRowContext(ctx, bindingControlSelect+` WHERE c.control_id=?`, controlID))
	if errors.Is(err, sql.ErrNoRows) {
		return BindingControl{}, false, nil
	}
	return control, err == nil, err
}

func scanBindingControl(row interface{ Scan(...any) error }) (BindingControl, error) {
	var c BindingControl
	var options string
	var binding, target, outcome, result, reason sql.NullString
	var received, updated string
	if err := row.Scan(&c.ControlID, &binding, &c.Source, &c.Scope, &target, &c.OperationVersion, &c.RequestDigest, &c.HoldID, &options,
		&c.Revision, &c.CoreRetired, &c.State, &outcome, &result, &reason, &received, &updated, &c.DecisionReported, &c.Decision); err != nil {
		return BindingControl{}, err
	}
	c.BindingID, c.TargetCommandID, c.Outcome = binding.String, target.String, outcome.String
	c.PendingReason = reason.String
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

// BindingCreators lists every creator record of a binding, whatever its
// state: its launch attempts and its creating reservation, if any. Removal
// proof counts them and resolves each one.
func (s *Store) BindingCreators(ctx context.Context, bindingID string) ([]WorkerLaunchAttempt, []BindingReservation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_id,binding_id,command_id,purpose,state,process_evidence FROM worker_launch_attempts WHERE binding_id=? ORDER BY started_at,attempt_id`, bindingID)
	if err != nil {
		return nil, nil, err
	}
	var attempts []WorkerLaunchAttempt
	for rows.Next() {
		var a WorkerLaunchAttempt
		var encoded []byte
		if err := rows.Scan(&a.ID, &a.BindingID, &a.CommandID, &a.Purpose, &a.State, &encoded); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if len(encoded) > 0 {
			a.ProcessEvidence = &nativeprocess.Identity{}
			if err := json.Unmarshal(encoded, a.ProcessEvidence); err != nil || !a.ProcessEvidence.Valid() {
				rows.Close()
				return nil, nil, errors.New("invalid worker launch process evidence")
			}
		}
		attempts = append(attempts, a)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, nil, err
	}
	reservations, err := s.listReservations(ctx, ` WHERE binding_id=? ORDER BY created_at,command_id`, []any{bindingID})
	return attempts, reservations, err
}

// SettleUnresolvedLaunch closes an unresolved launch attempt once its exact
// recorded process group is proved absent. Without recorded evidence an
// attempt stays unresolved: a missing identity is never proof.
func (s *Store) SettleUnresolvedLaunch(ctx context.Context, attemptID string, absent nativeprocess.Identity) error {
	if !absent.Valid() {
		return ErrPhase
	}
	encoded, err := json.Marshal(absent)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE worker_launch_attempts SET state='closed' WHERE attempt_id=? AND state='unresolved' AND process_evidence=?`, attemptID, encoded)
	return requireLaunchUpdate(result, err)
}

// SettleUnresolvedReservation fails an unresolved creating reservation once
// its exact recorded process group is proved absent; no binding was created
// by it.
func (s *Store) SettleUnresolvedReservation(ctx context.Context, commandID string, absent nativeprocess.Identity) error {
	if !absent.Valid() {
		return ErrPhase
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
	if r.State != "launch_unresolved" || r.ProcessEvidence == nil || *r.ProcessEvidence != absent {
		return ErrPhase
	}
	if _, err := tx.ExecContext(ctx, `UPDATE binding_reservations SET state='failed',terminal_code='interrupted_before_create',terminal_summary=?,updated_at=? WHERE command_id=? AND state='launch_unresolved'`,
		"removal proved the exact attempted controller and owned process group gone; no binding was created",
		time.Now().UTC().Format(time.RFC3339Nano), commandID); err != nil {
		return err
	}
	return tx.Commit()
}

// RemovalView is the manager-side detail of a binding's removal: every
// control with its state and result, and every creator with its state. The
// core keeps only the bounded summary; this is where the detail lives.
type RemovalView struct {
	Controls []RemovalControlView `json:"controls"`
	Creators []RemovalCreatorView `json:"creators"`
}

type RemovalControlView struct {
	ControlID   string          `json:"control_id"`
	Source      string          `json:"source"`
	State       string          `json:"state"`
	CoreRetired bool            `json:"core_retired"`
	Result      json.RawMessage `json:"result"`
	// PendingReason is null unless a pending control is waiting on something.
	PendingReason *string `json:"pending_reason"`
}

type RemovalCreatorView struct {
	Kind            string `json:"kind"`
	ID              string `json:"id"`
	State           string `json:"state"`
	ProcessRecorded bool   `json:"process_recorded"`
}

// BindingRemoval returns a binding's removal detail, or nil when no removal
// was ever admitted for it.
func (s *Store) BindingRemoval(ctx context.Context, bindingID string) (*RemovalView, error) {
	rows, err := s.db.QueryContext(ctx, bindingControlSelect+` WHERE c.binding_id=? ORDER BY c.received_at,c.control_id`, bindingID)
	if err != nil {
		return nil, err
	}
	view := &RemovalView{Controls: []RemovalControlView{}, Creators: []RemovalCreatorView{}}
	for rows.Next() {
		control, err := scanBindingControl(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		result := control.Result
		if len(result) == 0 {
			result = json.RawMessage("null")
		}
		entry := RemovalControlView{ControlID: control.ControlID, Source: control.Source, State: control.State, CoreRetired: control.CoreRetired, Result: result}
		if control.PendingReason != "" {
			reason := control.PendingReason
			entry.PendingReason = &reason
		}
		view.Controls = append(view.Controls, entry)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(view.Controls) == 0 {
		return nil, nil
	}
	attempts, reservations, err := s.BindingCreators(ctx, bindingID)
	if err != nil {
		return nil, err
	}
	for _, attempt := range attempts {
		view.Creators = append(view.Creators, RemovalCreatorView{Kind: "launch_attempt", ID: attempt.ID, State: attempt.State, ProcessRecorded: attempt.ProcessEvidence != nil})
	}
	for _, reservation := range reservations {
		view.Creators = append(view.Creators, RemovalCreatorView{Kind: "reservation", ID: reservation.CommandID, State: reservation.State, ProcessRecorded: reservation.ProcessEvidence != nil})
	}
	return view, nil
}

// ControlHoldID is the exact successor hold that covers a control's
// cleanup: one hold per control.
func ControlHoldID(controlID string) string { return "ctl:" + controlID }

// settleRecordedCreatorsTx proves, from the store's own records, the pending
// creator links of an obligation revision whose creator has ended: a captured
// command whose journal is terminal and no longer active, a launch attempt no
// longer in flight or unresolved, a reservation no longer open. A creator
// still running stays pending.
func settleRecordedCreatorsTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.resource_id,r.kind,r.identity FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND l.disposition='pending' AND l.required_action='settle'
 AND ((r.kind='captured_creator' AND EXISTS (SELECT 1 FROM journals j WHERE j.command_id=r.identity AND j.terminal!=''
       AND NOT EXISTS (SELECT 1 FROM bindings b WHERE b.active_command_id=j.command_id)))
  -- An abandoned command with no journal never gets one (the abandon
  -- refuses its creation), so it created nothing.
  OR (r.kind='captured_creator' AND NOT EXISTS (SELECT 1 FROM journals j WHERE j.command_id=r.identity)
       AND EXISTS (SELECT 1 FROM binding_controls c WHERE c.source='abandon' AND c.target_command_id=r.identity))
  OR (r.kind='launch_attempt' AND EXISTS (SELECT 1 FROM worker_launch_attempts a WHERE a.attempt_id=r.identity AND a.state NOT IN ('attempted','unresolved')))
  OR (r.kind='reservation' AND EXISTS (SELECT 1 FROM binding_reservations v WHERE v.command_id=r.identity
       AND v.state NOT IN ('reserved','registered','launch_attempted','launch_unresolved')))
  OR (r.kind='inspection' AND EXISTS (SELECT 1 FROM inspection_attempts i WHERE i.attempt_id=r.identity AND i.state='closed')))`, controlID, revision)
	if err != nil {
		return err
	}
	type settled struct{ resource, kind, identity string }
	var ended []settled
	for rows.Next() {
		var item settled
		if err := rows.Scan(&item.resource, &item.kind, &item.identity); err != nil {
			rows.Close()
			return err
		}
		ended = append(ended, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, item := range ended {
		seq, err := nextCleanupSeq(ctx, tx)
		if err != nil {
			return err
		}
		evidence, err := json.Marshal(map[string]string{"settled_by_record": item.kind, "identity": item.identity})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO resource_proofs(proof_id,resource_id,action,observed_seq,evidence_json,observed_at) VALUES(?,?,'settle',?,?,?)`,
			cleanupID("prf_"), item.resource, seq, string(evidence), now); err != nil {
			return err
		}
		if err := satisfyLinksTx(ctx, tx, item.resource, ActionSettle); err != nil {
			return err
		}
	}
	return nil
}

// closedLinkTx reports whether the obligation revision's link to this
// creator was closed as unresolved by the operator (D9).
func closedLinkTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64, kind, identity string) bool {
	var found int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND l.disposition='unresolved_by_operator' AND r.kind=? AND r.identity=?`, controlID, revision, kind, identity).Scan(&found)
	return err == nil
}

// MarkDecisionReported records that the core acknowledged a cancel's
// decision. It is idempotent.
func (s *Store) MarkDecisionReported(ctx context.Context, controlID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE binding_controls SET decision_reported=1,updated_at=? WHERE control_id=?`,
		time.Now().UTC().Format(time.RFC3339Nano), controlID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

// SettleRecordedCreators proves, from the store's own records, the creator
// links of an open obligation revision whose creator has ended.
func (s *Store) SettleRecordedCreators(ctx context.Context, controlID string, revision int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := settleRecordedCreatorsTx(ctx, tx, controlID, revision); err != nil {
		return err
	}
	return tx.Commit()
}

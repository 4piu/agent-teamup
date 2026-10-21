package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// idempotentResendAdapter is the one adapter whose duplicate submission ID is
// proven to return the original item and run no second turn.
const idempotentResendAdapter = "opencode-service"

// DefaultTurnLogRetention is used until the configured value is set.
const DefaultTurnLogRetention = 2000

var (
	ErrDirectNotCancellable = errors.New("only a waiting direct message can be cancelled")
	ErrNotAuthorized        = errors.New("only the author or an operator may change a direct message")
	ErrDirectOrder          = errors.New("an earlier direct message must be submitted first")

	inputIDPattern = regexp.MustCompile(`^inp_[0-9abcdefghjkmnpqrstvwxyz]{26}$`)
)

// SetTurnLogRetention sets how many finished turn records are kept for each
// worker. Open records are never pruned.
func (s *Store) SetTurnLogRetention(max int) {
	s.workMu.Lock()
	s.turnRetention = max
	s.workMu.Unlock()
}

func (s *Store) turnLogRetention() int {
	s.workMu.Lock()
	defer s.workMu.Unlock()
	if s.turnRetention < 1 {
		return DefaultTurnLogRetention
	}
	return s.turnRetention
}

const turnSelect = `SELECT t.seq,t.turn_id,t.binding_id,COALESCE(t.member_id,''),COALESCE(b.adapter_id,''),t.native_session_id,t.trigger,
COALESCE(t.direct_message_id,''),COALESCE(t.native_input_id,''),COALESCE(t.onboarding_correlation,''),COALESCE(t.author_member_id,''),
t.text_sha256,t.text_bytes,COALESCE(t.native_key,''),COALESCE(t.native_turn_id,''),COALESCE(t.steered_into,''),t.control_events,t.state,COALESCE(t.disposition,''),
COALESCE(t.native_terminal,''),COALESCE(t.error,''),COALESCE(t.reject_reason,''),t.created_at,t.submitted_at,t.started_at,t.ended_at
FROM manager_turns t JOIN bindings b ON b.id=t.binding_id`

type turnScanner interface{ Scan(...any) error }

func scanTurn(row turnScanner) (turnlog.Turn, error) {
	var t turnlog.Turn
	var trigger, state, disposition, events, created string
	var submitted, started, ended sql.NullString
	if err := row.Scan(&t.Seq, &t.TurnID, &t.BindingID, &t.MemberID, &t.AdapterID, &t.NativeSessionID, &trigger,
		&t.DirectMessageID, &t.NativeInputID, &t.OnboardingCorrelation, &t.AuthorMemberID,
		&t.TextSHA256, &t.TextBytes, &t.NativeKey, &t.NativeTurnID, &t.SteeredInto, &events, &state, &disposition,
		&t.NativeTerminal, &t.Error, &t.RejectReason, &created, &submitted, &started, &ended); err != nil {
		return turnlog.Turn{}, err
	}
	t.Trigger, t.State, t.Disposition = turnlog.Trigger(trigger), turnlog.State(state), turnlog.Disposition(disposition)
	if err := json.Unmarshal([]byte(events), &t.ControlEvents); err != nil {
		return turnlog.Turn{}, err
	}
	var err error
	if t.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return turnlog.Turn{}, err
	}
	for _, pair := range []struct {
		from sql.NullString
		to   **time.Time
	}{{submitted, &t.SubmittedAt}, {started, &t.StartedAt}, {ended, &t.EndedAt}} {
		if pair.from.Valid {
			parsed, err := time.Parse(time.RFC3339Nano, pair.from.String)
			if err != nil {
				return turnlog.Turn{}, err
			}
			*pair.to = &parsed
		}
	}
	return t, nil
}

func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

// nullStamp is a time the caller may not know: the zero time is NULL.
func nullStamp(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return stamp(at)
}

func getTurnTx(ctx context.Context, tx *sql.Tx, turnID string) (turnlog.Turn, error) {
	t, err := scanTurn(tx.QueryRowContext(ctx, turnSelect+` WHERE t.turn_id=?`, turnID))
	if errors.Is(err, sql.ErrNoRows) {
		return turnlog.Turn{}, ErrNotFound
	}
	return t, err
}

// GetTurn returns one turn record.
func (s *Store) GetTurn(ctx context.Context, turnID string) (turnlog.Turn, error) {
	t, err := scanTurn(s.db.QueryRowContext(ctx, turnSelect+` WHERE t.turn_id=?`, turnID))
	if errors.Is(err, sql.ErrNoRows) {
		return turnlog.Turn{}, ErrNotFound
	}
	return t, err
}

// ListTurns returns a worker's turn records newest first. beforeSeq is the
// Seq of the last record of the previous page; zero starts at the newest.
func (s *Store) ListTurns(ctx context.Context, bindingID string, beforeSeq int64, limit int) ([]turnlog.Turn, error) {
	if limit < 1 {
		return nil, errors.New("limit must be positive")
	}
	query := turnSelect + ` WHERE t.binding_id=?1 AND (?2=0 OR t.seq<?2) ORDER BY t.seq DESC LIMIT ?3`
	rows, err := s.db.QueryContext(ctx, query, bindingID, beforeSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []turnlog.Turn
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		turns = append(turns, t)
	}
	return turns, rows.Err()
}

func validSubmission(sub turnlog.Submission) error {
	switch sub.Trigger {
	case turnlog.TriggerWake:
		// A wake the manager sees but did not number (an OpenCode inbox item)
		// is known by its native key alone.
		if sub.OnboardingCorrelation != "" || (sub.NativeInputID == "" && sub.NativeKey == "") ||
			(sub.NativeInputID != "" && !inputIDPattern.MatchString(sub.NativeInputID)) {
			return errors.New("a wake submission needs its native input ID or native key")
		}
	case turnlog.TriggerOnboarding:
		if !validText(sub.OnboardingCorrelation, 256) || sub.NativeInputID != "" {
			return errors.New("an onboarding submission needs its correlation and no input ID")
		}
	default:
		return errors.New("a direct message is queued with EnqueueDirect")
	}
	if !validText(sub.BindingID, 128) || !validText(sub.NativeSessionID, 256) || !digestPattern.MatchString(sub.TextSHA256) ||
		sub.TextBytes < 0 || len(sub.NativeKey) > 256 || strings.ContainsRune(sub.NativeKey, 0) {
		return errors.New("invalid turn submission")
	}
	return nil
}

// Submit records a wake or onboarding submission as `submitted`, before the
// native call. The same input (or onboarding correlation) returns the same
// record; the same input with different text is a conflict. A submission
// that was rejected earlier starts a new record, so the rejection stays
// visible.
func (s *Store) Submit(ctx context.Context, sub turnlog.Submission) (string, error) {
	if err := validSubmission(sub); err != nil {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	b, err := getBindingTx(ctx, tx, sub.BindingID)
	if err != nil {
		return "", err
	}
	if removalFenced(b) {
		return "", ErrWorkerRemoving
	}
	var existing turnlog.Turn
	var found bool
	if sub.Trigger == turnlog.TriggerWake {
		if sub.NativeInputID != "" {
			existing, found, err = turnByInputTx(ctx, tx, sub.BindingID, sub.NativeInputID)
		}
		if err == nil && !found && sub.NativeKey != "" {
			existing, found, err = turnByKeyTx(ctx, tx, sub.BindingID, sub.NativeKey)
		}
	} else {
		existing, found, err = turnByOnboardingTx(ctx, tx, sub.BindingID, sub.OnboardingCorrelation)
	}
	if err != nil {
		return "", err
	}
	if found {
		if existing.TextSHA256 != sub.TextSHA256 {
			return "", ErrCommandConflict
		}
		return existing.TurnID, tx.Commit()
	}
	turnID, err := turnlog.NewID("trn")
	if err != nil {
		return "", err
	}
	now := stamp(time.Now())
	if _, err = tx.ExecContext(ctx, `INSERT INTO manager_turns(turn_id,binding_id,member_id,native_session_id,trigger,native_input_id,onboarding_correlation,
text_sha256,text_bytes,native_key,state,created_at,submitted_at) VALUES(?,?,?,?,?,?,?,?,?,?,'submitted',?,?)`,
		turnID, sub.BindingID, nullText(b.MemberID), sub.NativeSessionID, string(sub.Trigger), nullText(sub.NativeInputID), nullText(sub.OnboardingCorrelation),
		sub.TextSHA256, sub.TextBytes, nullText(sub.NativeKey), now, now); err != nil {
		return "", err
	}
	return turnID, tx.Commit()
}

func nullText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func turnByInputTx(ctx context.Context, tx *sql.Tx, bindingID, inputID string) (turnlog.Turn, bool, error) {
	t, err := scanTurn(tx.QueryRowContext(ctx, turnSelect+` WHERE t.binding_id=? AND t.native_input_id=? AND t.state<>'rejected'`, bindingID, inputID))
	if errors.Is(err, sql.ErrNoRows) {
		return turnlog.Turn{}, false, nil
	}
	return t, err == nil, err
}

func turnByKeyTx(ctx context.Context, tx *sql.Tx, bindingID, key string) (turnlog.Turn, bool, error) {
	t, err := scanTurn(tx.QueryRowContext(ctx, turnSelect+` WHERE t.binding_id=? AND t.native_key=? AND t.state<>'rejected'`, bindingID, key))
	if errors.Is(err, sql.ErrNoRows) {
		return turnlog.Turn{}, false, nil
	}
	return t, err == nil, err
}

func turnByOnboardingTx(ctx context.Context, tx *sql.Tx, bindingID, correlation string) (turnlog.Turn, bool, error) {
	t, err := scanTurn(tx.QueryRowContext(ctx, turnSelect+` WHERE t.binding_id=? AND t.onboarding_correlation=?`, bindingID, correlation))
	if errors.Is(err, sql.ErrNoRows) {
		return turnlog.Turn{}, false, nil
	}
	return t, err == nil, err
}

// Admit records the native turn ID, and when the turn started (the zero time
// when that is not known yet), once the harness definitely took the
// submission. It clears the fault an uncertain answer recorded: admission is
// definite. A direct message keeps its payload until native history first
// correlates the key.
func (s *Store) Admit(ctx context.Context, turnID, nativeTurnID string, at time.Time) error {
	if nativeTurnID != "" && !validText(nativeTurnID, 256) {
		return errors.New("invalid native turn ID")
	}
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.State != turnlog.StateSubmitted && t.State != turnlog.StateEnded {
			return ErrPhase
		}
		if _, err := tx.ExecContext(ctx, `UPDATE manager_turns SET native_turn_id=COALESCE(native_turn_id,?),
started_at=COALESCE(started_at,?),error=CASE WHEN error=? OR state='submitted' THEN NULL ELSE error END WHERE turn_id=?`,
			nullText(nativeTurnID), nullStamp(at), turnlog.DeliveryUncertain, turnID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE manager_direct_messages SET attempt_state='admitted' WHERE turn_id=? AND attempt_state='attempting'`, turnID)
		return err
	})
}

// MarkSteeredInto records the running native turn that accepted this direct
// input. It is idempotent for the same turn and rejects conflicting receipts.
func (s *Store) MarkSteeredInto(ctx context.Context, turnID, nativeTurnID string) error {
	if !validText(nativeTurnID, 256) {
		return errors.New("a steer needs its native turn")
	}
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.Trigger != turnlog.TriggerDirect || (t.State != turnlog.StateSubmitted && t.State != turnlog.StateEnded) {
			return ErrPhase
		}
		if t.SteeredInto != "" && t.SteeredInto != nativeTurnID {
			return ErrCommandConflict
		}
		_, err := tx.ExecContext(ctx, `UPDATE manager_turns SET steered_into=? WHERE turn_id=?`, nativeTurnID, turnID)
		return err
	})
}

// DirectPayload is the bounded conversation projection's source while native
// history has not yet correlated a direct message.
type DirectPayload struct {
	Text, SubmittedText, AttemptState string
}

// DirectPayloads returns kept payloads by turn ID. Missing rows are omitted.
func (s *Store) DirectPayloads(ctx context.Context, turnIDs []string) (map[string]DirectPayload, error) {
	result := map[string]DirectPayload{}
	for _, turnID := range turnIDs {
		var value DirectPayload
		err := s.db.QueryRowContext(ctx, `SELECT text,COALESCE(submitted_text,''),attempt_state FROM manager_direct_messages WHERE turn_id=?`, turnID).
			Scan(&value.Text, &value.SubmittedText, &value.AttemptState)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		result[turnID] = value
	}
	return result, nil
}

// CorrelateDirect transfers custody to native history on its first exact key
// match. Repeats are harmless.
func (s *Store) CorrelateDirect(ctx context.Context, turnID string) error {
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.Trigger != turnlog.TriggerDirect || (t.State != turnlog.StateSubmitted && t.State != turnlog.StateEnded) {
			return ErrPhase
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_messages WHERE turn_id=?`, turnID)
		return err
	})
}

// Started records that the manager observed a submitted turn running. It
// changes nothing else: no admission, no native ID, no kept payload.
func (s *Store) Started(ctx context.Context, turnID string, at time.Time) error {
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.State != turnlog.StateSubmitted {
			return nil
		}
		_, err := tx.ExecContext(ctx, `UPDATE manager_turns SET started_at=COALESCE(started_at,?) WHERE turn_id=?`, stamp(at), turnID)
		return err
	})
}

func (s *Store) inTurnTx(ctx context.Context, turnID string, fn func(*sql.Tx, turnlog.Turn) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t, err := getTurnTx(ctx, tx, turnID)
	if err != nil {
		return err
	}
	if err := fn(tx, t); err != nil {
		return err
	}
	return tx.Commit()
}

// Reject records that a submission definitely had no native effect. A direct
// message's kept payload is deleted: nothing was sent.
func (s *Store) Reject(ctx context.Context, turnID, reason string) error {
	if !validText(reason, 256) {
		return errors.New("a rejection needs its reason code")
	}
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.State == turnlog.StateRejected && t.RejectReason == reason {
			return nil
		}
		if t.State != turnlog.StateSubmitted {
			return ErrPhase
		}
		// A direct message the harness answered "busy" had no effect and keeps
		// its place: it goes back to waiting, not to rejected.
		if t.Trigger == turnlog.TriggerDirect && reason == turnlog.ReasonBusy {
			return deferDirectTx(ctx, tx, turnID)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE manager_turns SET state='rejected',reject_reason=?,error=NULL WHERE turn_id=?`, reason, turnID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_messages WHERE turn_id=?`, turnID); err != nil {
			return err
		}
		return s.pruneTx(ctx, tx, t.BindingID)
	})
}

// Uncertain keeps a turn submitted and records the fault that left its native
// effect unknown.
func (s *Store) Uncertain(ctx context.Context, turnID, message string) error {
	if !validText(message, 1024) {
		message = truncateText(message, 1024)
	}
	if message == "" {
		return errors.New("an uncertain submission needs its fault")
	}
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.State != turnlog.StateSubmitted {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE manager_turns SET error=? WHERE turn_id=?`, message, turnID); err != nil {
			return err
		}
		return keepDirectUncertainTx(ctx, tx, turnID)
	})
}

// keepDirectUncertainTx moves a direct message's kept payload from attempting
// to uncertain: the native effect cannot be told, so the author may send it
// again or discard it, and the late arrival of its key is still looked for.
func keepDirectUncertainTx(ctx context.Context, tx *sql.Tx, turnID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE manager_direct_messages SET attempt_state='uncertain' WHERE turn_id=? AND attempt_state='attempting'`, turnID)
	return err
}

func truncateText(value string, limit int) string {
	value = strings.TrimSpace(strings.ReplaceAll(value, "\x00", ""))
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

// End records the native terminal value. The first end wins; a repeat of it
// is a no-op. An admitted direct payload is deleted at settlement; an
// unadmitted payload becomes uncertain so late-key recovery remains possible.
func (s *Store) End(ctx context.Context, turnID string, terminal turnlog.Terminal) error {
	if !terminal.Disposition.Valid() {
		return errors.New("invalid disposition")
	}
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.State == turnlog.StateEnded {
			return nil
		}
		if t.State != turnlog.StateSubmitted {
			return ErrPhase
		}
		terminal = turnlog.AdjustForControls(terminal, t.ControlEvents)
		at := terminal.At
		if at.IsZero() {
			at = time.Now()
		}
		native := truncateText(terminal.NativeTerminal, 512)
		if _, err := tx.ExecContext(ctx, `UPDATE manager_turns SET state='ended',disposition=?,native_terminal=?,error=COALESCE(?,CASE WHEN error=? THEN NULL ELSE error END),
ended_at=? WHERE turn_id=?`,
			string(terminal.Disposition), nullText(native), nullText(truncateText(terminal.Error, 1024)), turnlog.DeliveryUncertain, stamp(at), turnID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_messages WHERE turn_id=? AND attempt_state='admitted'`, turnID); err != nil {
			return err
		}
		if err := keepDirectUncertainTx(ctx, tx, turnID); err != nil {
			return err
		}
		return s.pruneTx(ctx, tx, t.BindingID)
	})
}

// activeTurnIDs returns the turns a control acts on for a worker: those that
// started and have not ended, with no recorded delivery fault, and any other
// submission that joined the same native turn. A queued submission, a stale
// record and an uncertain one are not the active turn.
func activeTurnIDsTx(ctx context.Context, tx *sql.Tx, bindingID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT turn_id FROM manager_turns WHERE binding_id=?1 AND state='submitted' AND error IS NULL
AND (started_at IS NOT NULL OR (native_turn_id IS NOT NULL AND native_turn_id IN
  (SELECT native_turn_id FROM manager_turns WHERE binding_id=?1 AND state='submitted' AND error IS NULL AND started_at IS NOT NULL)))
ORDER BY seq`, bindingID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, errors.Join(rows.Err(), rows.Close())
}

// Control appends a control event to the worker's active turn. A control with
// no active turn leaves no record: controls are not turns.
func (s *Store) Control(ctx context.Context, bindingID, kind, result string) error {
	if !validText(kind, 64) || !validText(result, 256) {
		return errors.New("a control event needs its kind and result")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := activeTurnIDsTx(ctx, tx, bindingID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := appendControlEventTx(ctx, tx, id, kind, result); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ControlTurn appends a control event to one turn that is still open.
func (s *Store) ControlTurn(ctx context.Context, turnID, kind, result string) error {
	if !validText(kind, 64) || !validText(result, 256) {
		return errors.New("a control event needs its kind and result")
	}
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.State != turnlog.StateSubmitted {
			return nil
		}
		return appendControlEventTx(ctx, tx, turnID, kind, result)
	})
}

func appendControlEventTx(ctx context.Context, tx *sql.Tx, turnID, kind, result string) error {
	var encoded string
	if err := tx.QueryRowContext(ctx, `SELECT control_events FROM manager_turns WHERE turn_id=?`, turnID).Scan(&encoded); err != nil {
		return err
	}
	var events []turnlog.ControlEvent
	if err := json.Unmarshal([]byte(encoded), &events); err != nil {
		return err
	}
	events = append(events, turnlog.ControlEvent{Kind: kind, At: time.Now().UTC(), Result: result})
	updated, err := json.Marshal(events)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE manager_turns SET control_events=? WHERE turn_id=?`, string(updated), turnID)
	return err
}

// pruneTx keeps the newest finished records of a worker. Open records, and a
// finished record whose direct payload is still kept, are never pruned.
func (s *Store) pruneTx(ctx context.Context, tx *sql.Tx, bindingID string) error {
	if err := s.pruneFinished(ctx, tx, bindingID); err != nil {
		return err
	}
	// A key record outlives nothing it names.
	if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_requests WHERE binding_id=?1 AND turn_id NOT IN (SELECT turn_id FROM manager_turns WHERE binding_id=?1)`, bindingID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_steers WHERE turn_id NOT IN (SELECT turn_id FROM manager_turns)`)
	return err
}

func (s *Store) pruneFinished(ctx context.Context, tx *sql.Tx, bindingID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM manager_turns WHERE binding_id=?1 AND state IN ('ended','rejected','cancelled_before_submit')
AND NOT EXISTS (SELECT 1 FROM manager_direct_messages d WHERE d.turn_id=manager_turns.turn_id)
AND seq NOT IN (SELECT seq FROM manager_turns WHERE binding_id=?1 AND state IN ('ended','rejected','cancelled_before_submit') ORDER BY seq DESC LIMIT ?2)`,
		bindingID, s.turnLogRetention())
	return err
}

// DirectRequest is a direct message to queue for a worker.
type DirectRequest struct {
	BindingID, AuthorMemberID, Text string
	// MaxBytes is the message size limit; zero means the caller already
	// checked it.
	MaxBytes int
}

// DirectMessage is a kept payload with its turn record.
type DirectMessage struct {
	Turn turnlog.Turn
	// Text is the author's text, kept for Send again; SubmittedText is exactly
	// what was sent (header and text), kept so an idempotent send can repeat it.
	Text, SubmittedText string
	AttemptState        string
	AttemptedAt         *time.Time
}

const directSelect = `SELECT d.text,d.attempt_state,d.attempted_at,COALESCE(d.submitted_text,'') FROM manager_direct_messages d WHERE d.turn_id=?`

func validDirectText(text string, max int) bool {
	return text != "" && utf8.ValidString(text) && !strings.ContainsRune(text, 0) && (max <= 0 || len(text) <= max)
}

// EnqueueDirect writes a direct message's payload and its `pending` turn
// before anything is sent. It is addressed to the worker, not to a session:
// the session is recorded when the message is submitted.
func (s *Store) EnqueueDirect(ctx context.Context, request DirectRequest) (DirectMessage, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DirectMessage{}, err
	}
	defer tx.Rollback()
	message, err := enqueueDirectTx(ctx, tx, request)
	if err != nil {
		return DirectMessage{}, err
	}
	return message, tx.Commit()
}

func enqueueDirectTx(ctx context.Context, tx *sql.Tx, request DirectRequest) (DirectMessage, error) {
	if !validText(request.BindingID, 128) || !validText(request.AuthorMemberID, 128) || !validDirectText(request.Text, request.MaxBytes) {
		return DirectMessage{}, errors.New("a direct message needs a worker, an author and valid text")
	}
	b, err := getBindingTx(ctx, tx, request.BindingID)
	if err != nil {
		return DirectMessage{}, err
	}
	if removalFenced(b) {
		return DirectMessage{}, ErrWorkerRemoving
	}
	session := b.NativeLocator
	if session == "" {
		return DirectMessage{}, ErrUnsafeState
	}
	ids := map[string]string{}
	for _, prefix := range []string{"trn", "chat", "inp"} {
		if ids[prefix], err = turnlog.NewID(prefix); err != nil {
			return DirectMessage{}, err
		}
	}
	digest, size := turnlog.Digest(request.Text)
	now := stamp(time.Now())
	if _, err = tx.ExecContext(ctx, `INSERT INTO manager_turns(turn_id,binding_id,member_id,native_session_id,trigger,direct_message_id,native_input_id,author_member_id,
text_sha256,text_bytes,state,created_at) VALUES(?,?,?,?,'direct',?,?,?,?,?,'pending',?)`,
		ids["trn"], request.BindingID, nullText(b.MemberID), session, ids["chat"], ids["inp"], request.AuthorMemberID, digest, size, now); err != nil {
		return DirectMessage{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO manager_direct_messages(direct_message_id,turn_id,binding_id,author_member_id,native_input_id,text_sha256,text,attempt_state,created_at)
VALUES(?,?,?,?,?,?,?,'queued',?)`, ids["chat"], ids["trn"], request.BindingID, request.AuthorMemberID, ids["inp"], digest, request.Text, now); err != nil {
		return DirectMessage{}, err
	}
	return directTx(ctx, tx, ids["trn"])
}

func directTx(ctx context.Context, tx *sql.Tx, turnID string) (DirectMessage, error) {
	t, err := getTurnTx(ctx, tx, turnID)
	if err != nil {
		return DirectMessage{}, err
	}
	message := DirectMessage{Turn: t}
	var attempted sql.NullString
	err = tx.QueryRowContext(ctx, directSelect, turnID).Scan(&message.Text, &message.AttemptState, &attempted, &message.SubmittedText)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DirectMessage{}, err
	}
	if attempted.Valid {
		at, err := time.Parse(time.RFC3339Nano, attempted.String)
		if err != nil {
			return DirectMessage{}, err
		}
		message.AttemptedAt = &at
	}
	return message, nil
}

// NextDirect returns the oldest queued direct message of a worker, in
// created order, or false when none waits.
func (s *Store) NextDirect(ctx context.Context, bindingID string) (DirectMessage, bool, error) {
	var turnID string
	err := s.db.QueryRowContext(ctx, `SELECT d.turn_id FROM manager_direct_messages d JOIN manager_turns t ON t.turn_id=d.turn_id
WHERE d.binding_id=? AND d.attempt_state='queued' AND t.state='pending' ORDER BY t.seq LIMIT 1`, bindingID).Scan(&turnID)
	if errors.Is(err, sql.ErrNoRows) {
		return DirectMessage{}, false, nil
	}
	if err != nil {
		return DirectMessage{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DirectMessage{}, false, err
	}
	defer tx.Rollback()
	message, err := directTx(ctx, tx, turnID)
	return message, err == nil, err
}

// GetDirect returns a direct message's turn and its kept payload, if any.
func (s *Store) GetDirect(ctx context.Context, turnID string) (DirectMessage, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DirectMessage{}, err
	}
	defer tx.Rollback()
	return directTx(ctx, tx, turnID)
}

// BeginDirectAttempt commits `attempting` before the native call. It is the
// message's submission: the turn becomes `submitted` on the worker's current
// native session, in FIFO order, and records the digest and size of the text
// actually submitted (the header plus the author's text). From here a crash
// leaves a row to reconcile.
func (s *Store) BeginDirectAttempt(ctx context.Context, turnID, nativeSessionID, nativeKey, submittedSHA256 string, submittedBytes int64) (DirectMessage, error) {
	return s.beginDirect(ctx, turnID, nativeSessionID, nativeKey, submittedSHA256, submittedBytes, "")
}

// BeginDirectSubmission is BeginDirectAttempt for text the manager is about to
// send: it records the digest and size of submittedText and keeps the text with
// the payload, so the same text can be sent again with the same ID.
func (s *Store) BeginDirectSubmission(ctx context.Context, turnID, nativeSessionID, nativeKey, submittedText string) (DirectMessage, error) {
	if !validDirectText(submittedText, 0) {
		return DirectMessage{}, errors.New("a submission needs its text")
	}
	digest, size := turnlog.Digest(submittedText)
	return s.beginDirect(ctx, turnID, nativeSessionID, nativeKey, digest, size, submittedText)
}

func (s *Store) beginDirect(ctx context.Context, turnID, nativeSessionID, nativeKey, submittedSHA256 string, submittedBytes int64, submittedText string) (DirectMessage, error) {
	if !validText(nativeSessionID, 256) || len(nativeKey) > 256 || strings.ContainsRune(nativeKey, 0) || !digestPattern.MatchString(submittedSHA256) || submittedBytes < 0 {
		return DirectMessage{}, errors.New("a direct message needs the native session it is submitted to")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DirectMessage{}, err
	}
	defer tx.Rollback()
	t, err := getTurnTx(ctx, tx, turnID)
	if err != nil {
		return DirectMessage{}, err
	}
	if t.Trigger != turnlog.TriggerDirect || t.State != turnlog.StatePending {
		return DirectMessage{}, ErrPhase
	}
	b, err := getBindingTx(ctx, tx, t.BindingID)
	if err != nil {
		return DirectMessage{}, err
	}
	if removalFenced(b) {
		return DirectMessage{}, ErrWorkerRemoving
	}
	var older int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM manager_direct_messages d JOIN manager_turns x ON x.turn_id=d.turn_id
WHERE d.binding_id=? AND d.attempt_state='queued' AND x.state='pending' AND x.seq<?`, t.BindingID, t.Seq).Scan(&older); err != nil {
		return DirectMessage{}, err
	}
	if older != 0 {
		return DirectMessage{}, ErrDirectOrder
	}
	now := stamp(time.Now())
	if _, err = tx.ExecContext(ctx, `UPDATE manager_turns SET state='submitted',native_session_id=?,native_key=?,text_sha256=?,text_bytes=?,submitted_at=?,error=NULL WHERE turn_id=?`, nativeSessionID, nullText(nativeKey), submittedSHA256, submittedBytes, now, turnID); err != nil {
		return DirectMessage{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE manager_direct_messages SET attempt_state='attempting',attempted_at=?,submitted_text=? WHERE turn_id=? AND attempt_state='queued'`, now, nullText(submittedText), turnID); err != nil {
		return DirectMessage{}, err
	}
	message, err := directTx(ctx, tx, turnID)
	if err != nil {
		return DirectMessage{}, err
	}
	return message, tx.Commit()
}

// DeferDirect returns a message to `pending` after a definite busy answer:
// the native call had no effect, and it keeps its place in the queue.
func (s *Store) DeferDirect(ctx context.Context, turnID string) error {
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.Trigger != turnlog.TriggerDirect || t.State != turnlog.StateSubmitted {
			return ErrPhase
		}
		return deferDirectTx(ctx, tx, turnID)
	})
}

func deferDirectTx(ctx context.Context, tx *sql.Tx, turnID string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE manager_turns SET state='pending',submitted_at=NULL,started_at=NULL,error=NULL WHERE turn_id=?`, turnID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE manager_direct_messages SET attempt_state='queued',attempted_at=NULL,submitted_text=NULL WHERE turn_id=?`, turnID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrPhase
	}
	return nil
}

// CancelDirect cancels a message that is still waiting. Only its author or an
// operator may.
func (s *Store) CancelDirect(ctx context.Context, turnID, actorMemberID string, operator bool) error {
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if t.Trigger != turnlog.TriggerDirect {
			return ErrDirectNotCancellable
		}
		if !operator && t.AuthorMemberID != actorMemberID {
			return ErrNotAuthorized
		}
		if t.State == turnlog.StateCancelledBeforeSubmit && t.RejectReason == turnlog.ReasonCancelled {
			return nil
		}
		if t.State != turnlog.StatePending {
			return ErrDirectNotCancellable
		}
		return cancelPendingDirectTx(ctx, tx, t, turnlog.ReasonCancelled, s)
	})
}

func cancelPendingDirectTx(ctx context.Context, tx *sql.Tx, t turnlog.Turn, reason string, s *Store) error {
	if _, err := tx.ExecContext(ctx, `UPDATE manager_turns SET state='cancelled_before_submit',reject_reason=? WHERE turn_id=? AND state='pending'`, reason, t.TurnID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_messages WHERE turn_id=?`, t.TurnID); err != nil {
		return err
	}
	return s.pruneTx(ctx, tx, t.BindingID)
}

// cancelPendingForBindingTx ends every waiting direct message of a worker
// being removed.
func (s *Store) cancelPendingForBindingTx(ctx context.Context, tx *sql.Tx, bindingID string) error {
	rows, err := tx.QueryContext(ctx, turnSelect+` WHERE t.binding_id=? AND t.state='pending'`, bindingID)
	if err != nil {
		return err
	}
	var pending []turnlog.Turn
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, t)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, t := range pending {
		if err := cancelPendingDirectTx(ctx, tx, t, turnlog.ReasonWorkerRemoved, s); err != nil {
			return err
		}
	}
	return nil
}

// deleteWorkerTurnsTx drops a removed worker's turn records and payloads.
func deleteWorkerTurnsTx(ctx context.Context, tx *sql.Tx, bindingID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_messages WHERE binding_id=?`, bindingID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_requests WHERE binding_id=?`, bindingID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_steers WHERE turn_id IN (SELECT turn_id FROM manager_turns WHERE binding_id=?)`, bindingID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM manager_turns WHERE binding_id=?`, bindingID)
	return err
}

// DiscardDirect deletes the payload of a message whose delivery is uncertain.
// The turn stays submitted: the reader keeps looking for its key.
func (s *Store) DiscardDirect(ctx context.Context, turnID, actorMemberID string, operator bool) error {
	return s.inTurnTx(ctx, turnID, func(tx *sql.Tx, t turnlog.Turn) error {
		if !operator && t.AuthorMemberID != actorMemberID {
			return ErrNotAuthorized
		}
		var state string
		err := tx.QueryRowContext(ctx, `SELECT attempt_state FROM manager_direct_messages WHERE turn_id=?`, turnID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPhase
		}
		if err != nil {
			return err
		}
		if state != turnlog.AttemptUncertain {
			return ErrPhase
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM manager_direct_messages WHERE turn_id=?`, turnID); err != nil {
			return err
		}
		return s.pruneTx(ctx, tx, t.BindingID)
	})
}

// ResendDirect queues the kept text of an uncertain message as a new direct
// message (new chat and input IDs) and deletes the old payload. The old turn
// stays, and the reader keeps checking its key.
func (s *Store) ResendDirect(ctx context.Context, turnID, actorMemberID string, operator bool) (DirectMessage, error) {
	old, err := s.GetDirect(ctx, turnID)
	if err != nil {
		return DirectMessage{}, err
	}
	if !operator && old.Turn.AuthorMemberID != actorMemberID {
		return DirectMessage{}, ErrNotAuthorized
	}
	if old.AttemptState != turnlog.AttemptUncertain {
		return DirectMessage{}, ErrPhase
	}
	fresh, err := s.enqueueReplacing(ctx, old, actorMemberID)
	return fresh, err
}

func (s *Store) enqueueReplacing(ctx context.Context, old DirectMessage, actor string) (DirectMessage, error) {
	author := old.Turn.AuthorMemberID
	if author == "" {
		author = actor
	}
	if err := s.DiscardDirect(ctx, old.Turn.TurnID, old.Turn.AuthorMemberID, true); err != nil {
		return DirectMessage{}, err
	}
	return s.EnqueueDirect(ctx, DirectRequest{BindingID: old.Turn.BindingID, AuthorMemberID: author, Text: old.Text})
}

// Reconcile settles what a manager restart left open, using each adapter's
// reader. It never sends a payload again except through a Resender, and only
// for a harness whose duplicate ID is proven idempotent. Where the reader
// cannot tell, the record stays as it is.
func (s *Store) Reconcile(ctx context.Context, readers turnlog.Reconciliation) (turnlog.ReconcileReport, error) {
	var report turnlog.ReconcileReport
	if err := s.cancelPendingOfFencedWorkers(ctx, &report); err != nil {
		return report, err
	}
	attempts, err := s.attemptingDirects(ctx)
	if err != nil {
		return report, err
	}
	for _, message := range attempts {
		if err := s.reconcileAttempt(ctx, message, readers, &report); err != nil {
			return report, err
		}
	}
	open, err := s.openSubmitted(ctx)
	if err != nil {
		return report, err
	}
	for _, group := range groupBySession(open) {
		if err := s.reconcileGroup(ctx, group, readers, false, &report); err != nil {
			return report, err
		}
	}
	// A turn that ended with its message unadmitted still has its key looked
	// for: if the harness took the message after all, it is admitted and the
	// kept text goes, without ending the turn again.
	ended, err := s.endedUncertain(ctx)
	if err != nil {
		return report, err
	}
	for _, t := range ended {
		finder := readers.Finders[t.AdapterID]
		if finder == nil {
			continue
		}
		if finding, err := finder.Find(ctx, t); err == nil && finding.Found {
			if err := s.settleFound(ctx, t, finding); err != nil {
				return report, err
			}
			report.Settled++
		}
	}
	return report, nil
}

func (s *Store) endedUncertain(ctx context.Context) ([]turnlog.Turn, error) {
	rows, err := s.db.QueryContext(ctx, turnSelect+` WHERE t.state='ended' AND EXISTS (
SELECT 1 FROM manager_direct_messages d WHERE d.turn_id=t.turn_id AND d.attempt_state='uncertain') ORDER BY t.seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []turnlog.Turn
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		turns = append(turns, t)
	}
	return turns, rows.Err()
}

func (s *Store) cancelPendingOfFencedWorkers(ctx context.Context, report *turnlog.ReconcileReport) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.binding_id FROM manager_turns t JOIN bindings b ON b.id=t.binding_id
WHERE t.state='pending' AND b.binding_state IN ('removing','removed')`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range ids {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err = s.cancelPendingForBindingTx(ctx, tx, id); err == nil {
			err = tx.Commit()
		}
		tx.Rollback()
		if err != nil {
			return err
		}
		report.Cancelled++
	}
	return nil
}

func (s *Store) attemptingDirects(ctx context.Context) ([]DirectMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT turn_id FROM manager_direct_messages WHERE attempt_state='attempting' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	var messages []DirectMessage
	for _, id := range ids {
		message, err := s.GetDirect(ctx, id)
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, nil
}

func (s *Store) openSubmitted(ctx context.Context) ([]turnlog.Turn, error) {
	rows, err := s.db.QueryContext(ctx, turnSelect+` WHERE t.state='submitted' ORDER BY t.seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []turnlog.Turn
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		turns = append(turns, t)
	}
	return turns, rows.Err()
}

// settleFound applies a reader's finding to a turn: it is admitted, and ended
// if the native history shows its end. Settlement by key deletes any kept
// payload.
func (s *Store) settleFound(ctx context.Context, t turnlog.Turn, found turnlog.Finding) error {
	at := time.Now()
	if found.Terminal != nil && !found.Terminal.At.IsZero() {
		at = found.Terminal.At
	}
	if err := s.Admit(ctx, t.TurnID, found.NativeTurnID, at); err != nil {
		return err
	}
	// The native turn the message went into: its own, or the running turn that absorbed it.
	into := found.NativeTurnID
	if found.AbsorbedInto != "" {
		into = found.AbsorbedInto
	}
	if t.Trigger == turnlog.TriggerDirect {
		if _, err := s.db.ExecContext(ctx, `UPDATE manager_turns SET steered_into=? WHERE turn_id=? AND EXISTS (
 SELECT 1 FROM manager_direct_steers s WHERE s.turn_id=? AND s.outcome='claimed' AND s.mode='steer')`, into, t.TurnID, t.TurnID); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE manager_direct_steers SET outcome='accepted',steered_into=CASE WHEN mode='steer' THEN ? ELSE '' END
 WHERE turn_id=? AND outcome='claimed'`, into, t.TurnID); err != nil {
			return err
		}
		if err := s.CorrelateDirect(ctx, t.TurnID); err != nil {
			return err
		}
	}
	if found.AbsorbedInto != "" {
		// Any trigger: a wake or queued record that Claude took into a running turn went into that turn.
		if _, err := s.db.ExecContext(ctx, `UPDATE manager_turns SET steered_into=? WHERE turn_id=? AND (steered_into IS NULL OR steered_into='')`, found.AbsorbedInto, t.TurnID); err != nil {
			return err
		}
	}
	if found.Terminal != nil {
		return s.End(ctx, t.TurnID, *found.Terminal)
	}
	return nil
}

func (s *Store) reconcileAttempt(ctx context.Context, message DirectMessage, readers turnlog.Reconciliation, report *turnlog.ReconcileReport) error {
	t := message.Turn
	finder := readers.Finders[t.AdapterID]
	if finder == nil {
		// No reader: it cannot be told whether the harness took the message.
		// The row stays `attempting` and is reconciled when a reader exists.
		return nil
	}
	finding, err := finder.Find(ctx, t)
	if err != nil {
		return nil
	}
	if finding.Found {
		if err := s.settleFound(ctx, t, finding); err != nil {
			return err
		}
		report.Settled++
		return nil
	}
	// The reader looked and the key is not there: now, and only now, the
	// message may be sent again (a harness whose duplicate ID is proven
	// idempotent) or offered to the author as uncertain.
	if resender := readers.Resenders[t.AdapterID]; resender != nil && t.AdapterID == idempotentResendAdapter {
		// The text goes out exactly as it did the first time.
		sent := message.SubmittedText
		if sent == "" {
			sent = message.Text
		}
		outcome, nativeTurnID, detail, err := resender.Resend(ctx, t, sent)
		switch {
		case err == nil && outcome == turnlog.ResendAdmitted:
			if err := s.Admit(ctx, t.TurnID, nativeTurnID, time.Now()); err != nil {
				return err
			}
			report.Resent++
			return nil
		case err == nil && outcome == turnlog.ResendRejected:
			return s.Reject(ctx, t.TurnID, truncateText(detail, 256))
		}
	}
	return s.markDeliveryUncertain(ctx, t, report)
}

func (s *Store) markDeliveryUncertain(ctx context.Context, t turnlog.Turn, report *turnlog.ReconcileReport) error {
	err := s.inTurnTx(ctx, t.TurnID, func(tx *sql.Tx, current turnlog.Turn) error {
		if current.State != turnlog.StateSubmitted {
			return nil
		}
		if err := keepDirectUncertainTx(ctx, tx, t.TurnID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE manager_direct_steers SET outcome='uncertain',reason=? WHERE turn_id=? AND outcome='claimed'`, turnlog.DeliveryUncertain, t.TurnID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE manager_turns SET error=? WHERE turn_id=?`, turnlog.DeliveryUncertain, t.TurnID)
		return err
	})
	if err == nil {
		report.Uncertain++
	}
	return err
}

func (s *Store) reconcileSubmitted(ctx context.Context, t turnlog.Turn, readers turnlog.Reconciliation, report *turnlog.ReconcileReport) error {
	finder := readers.Finders[t.AdapterID]
	// Any key the record carries can be looked up: its native key, its input
	// or direct-message ID, or the correlation an onboarding was submitted with.
	if finder == nil || (t.NativeKey == "" && t.NativeInputID == "" && t.DirectMessageID == "" && t.OnboardingCorrelation == "") {
		return nil
	}
	finding, err := finder.Find(ctx, t)
	if err != nil {
		return nil
	}
	return s.applySubmittedFinding(ctx, t, finding, report)
}

// applySubmittedFinding settles a submitted record from what its reader found.
func (s *Store) applySubmittedFinding(ctx context.Context, t turnlog.Turn, finding turnlog.Finding, report *turnlog.ReconcileReport) error {
	if finding.Found {
		if err := s.settleFound(ctx, t, finding); err != nil {
			return err
		}
		report.Settled++
		return nil
	}
	if finding.Session == turnlog.SessionGone || finding.Session == turnlog.SessionReplaced {
		if err := s.End(ctx, t.TurnID, turnlog.Terminal{Disposition: turnlog.ConnectionLost, NativeTerminal: "", Error: "the native session ended or was replaced before the submission appeared"}); err != nil {
			return err
		}
		report.Ended++
	}
	return nil
}

// sessionGroup is the open records of one native session, which a reader that can scan once answers together.
type sessionGroup struct {
	adapter, binding, session string
	turns                     []turnlog.Turn
}

func groupBySession(turns []turnlog.Turn) []*sessionGroup {
	var groups []*sessionGroup
	index := map[string]*sessionGroup{}
	for _, t := range turns {
		key := t.AdapterID + "\x00" + t.BindingID + "\x00" + t.NativeSessionID
		group := index[key]
		if group == nil {
			group = &sessionGroup{adapter: t.AdapterID, binding: t.BindingID, session: t.NativeSessionID}
			index[key] = group
			groups = append(groups, group)
		}
		group.turns = append(group.turns, t)
	}
	return groups
}

// reconcileGroup settles one session's submitted records: with one scan when the reader offers it, record by record
// otherwise. onlyAbsorbed limits it to what the history shows ended or absorbed, leaving a record that is simply still
// running exactly as it is.
func (s *Store) reconcileGroup(ctx context.Context, group *sessionGroup, readers turnlog.Reconciliation, onlyAbsorbed bool, report *turnlog.ReconcileReport) error {
	finder := readers.Finders[group.adapter]
	many, ok := finder.(turnlog.ManyFinder)
	if !ok {
		if onlyAbsorbed {
			return nil
		}
		for _, t := range group.turns {
			if err := s.reconcileSubmitted(ctx, t, readers, report); err != nil {
				return err
			}
		}
		return nil
	}
	var asked []turnlog.Turn
	for _, t := range group.turns {
		if t.NativeKey != "" || t.NativeInputID != "" || t.DirectMessageID != "" || t.OnboardingCorrelation != "" {
			asked = append(asked, t)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	results, err := many.FindMany(ctx, asked)
	if err != nil {
		return nil // The reader could not tell: nothing is settled on a guess.
	}
	for _, t := range asked {
		result, answered := results[t.TurnID]
		if !answered || result.Err != nil {
			continue
		}
		if onlyAbsorbed && !(result.Finding.Found && (result.Finding.Terminal != nil || result.Finding.AbsorbedInto != "")) {
			continue
		}
		if err := s.applySubmittedFinding(ctx, t, result.Finding, report); err != nil {
			return err
		}
	}
	return nil
}

// SettleOpenForSession looks one native session's submitted records up in its history once, and settles those the
// history shows ended or absorbed into a turn. A record that is simply still running is left exactly as it is, and a
// reader that cannot tell leaves every record as it was.
func (s *Store) SettleOpenForSession(ctx context.Context, bindingID, nativeSessionID string, readers turnlog.Reconciliation) (turnlog.ReconcileReport, error) {
	var report turnlog.ReconcileReport
	turns, err := s.OpenForSession(ctx, bindingID, nativeSessionID)
	if err != nil {
		return report, err
	}
	for _, group := range groupBySession(turns) {
		if err := s.reconcileGroup(ctx, group, readers, true, &report); err != nil {
			return report, err
		}
	}
	return report, nil
}

// OpenForSession returns the open turns of a worker's native session.
func (s *Store) OpenForSession(ctx context.Context, bindingID, nativeSessionID string) ([]turnlog.Turn, error) {
	rows, err := s.db.QueryContext(ctx, turnSelect+` WHERE t.binding_id=? AND t.native_session_id=? AND t.state='submitted' ORDER BY t.seq`, bindingID, nativeSessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []turnlog.Turn
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		turns = append(turns, t)
	}
	return turns, rows.Err()
}

// EndOpenForSession ends every open turn of a worker's native session with
// the same native terminal value: a harness whose run closes several queued
// inputs at once (OpenCode's idle) reports one end for all of them.
func (s *Store) EndOpenForSession(ctx context.Context, bindingID, nativeSessionID string, terminal turnlog.Terminal) (int, error) {
	turns, err := s.OpenForSession(ctx, bindingID, nativeSessionID)
	if err != nil {
		return 0, err
	}
	for _, t := range turns {
		if err := s.End(ctx, t.TurnID, terminal); err != nil {
			return 0, err
		}
	}
	return len(turns), nil
}

// StartOpenForSession records that a run began for the oldest open turn of a
// worker's native session that has not started.
func (s *Store) StartOpenForSession(ctx context.Context, bindingID, nativeSessionID string, at time.Time) error {
	turns, err := s.OpenForSession(ctx, bindingID, nativeSessionID)
	if err != nil {
		return err
	}
	for _, t := range turns {
		if t.StartedAt == nil {
			return s.Admit(ctx, t.TurnID, "", at)
		}
	}
	return nil
}

// TurnsByKeys returns the worker's turn records that carry any of the keys: a
// native key, an input ID, a direct-message ID, a native turn ID or an
// onboarding correlation. It is how a native turn finds its records.
func (s *Store) TurnsByKeys(ctx context.Context, bindingID string, keys []string) ([]turnlog.Turn, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")
	args := make([]any, 0, 1+4*len(keys))
	args = append(args, bindingID)
	for i := 0; i < 5; i++ {
		for _, key := range keys {
			args = append(args, key)
		}
	}
	query := turnSelect + ` WHERE t.binding_id=? AND (t.native_key IN (` + placeholders + `) OR t.native_input_id IN (` + placeholders + `)
OR t.direct_message_id IN (` + placeholders + `) OR t.native_turn_id IN (` + placeholders + `) OR t.onboarding_correlation IN (` + placeholders + `)) ORDER BY t.seq DESC`
	return s.queryTurns(ctx, query, args...)
}

// LogOnlyCandidates returns the worker's records with a sequence strictly
// between after and before (zero before means no upper bound), newest first,
// that may have no native turn: every record the harness never took, every
// record that did not name a native turn, and a direct message whose payload
// is still in pre-history custody. A correlated record belongs to its native
// turn, wherever the history shows it.
func (s *Store) LogOnlyCandidates(ctx context.Context, bindingID string, after, before int64, limit int) ([]turnlog.Turn, error) {
	if limit < 1 {
		return nil, errors.New("limit must be positive")
	}
	query := turnSelect + ` WHERE t.binding_id=?1 AND t.seq>?2 AND (?3=0 OR t.seq<?3)
AND (t.native_turn_id IS NULL OR t.state IN ('rejected','cancelled_before_submit','pending') OR EXISTS (
 SELECT 1 FROM manager_direct_messages d WHERE d.turn_id=t.turn_id)) ORDER BY t.seq DESC LIMIT ?4`
	return s.queryTurns(ctx, query, bindingID, after, before, limit)
}

func (s *Store) queryTurns(ctx context.Context, query string, args ...any) ([]turnlog.Turn, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []turnlog.Turn
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		turns = append(turns, t)
	}
	return turns, rows.Err()
}

// AttemptStates returns the kept-payload state of direct messages by turn ID
// (queued, attempting, admitted, uncertain); a message with no kept payload is absent.
func (s *Store) AttemptStates(ctx context.Context, turnIDs []string) (map[string]string, error) {
	states := map[string]string{}
	if len(turnIDs) == 0 {
		return states, nil
	}
	args := make([]any, len(turnIDs))
	for i, id := range turnIDs {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `SELECT turn_id,attempt_state FROM manager_direct_messages WHERE turn_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(turnIDs)), ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, err
		}
		states[id] = state
	}
	return states, rows.Err()
}

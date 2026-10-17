package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// The cleanup coordinator's records (P3b): resources keyed by identity and
// shared by the obligations linked to them; each link carries its own required
// action and disposition; attempts reserve an uncertain effect; proofs come
// from exact attempts and are ordered by cleanup_sequence, never by clocks.

var (
	// ErrEffectReserved refuses a second effect on a resource and action whose
	// previous effect is still in flight or uncertain: only observation may
	// follow it.
	ErrEffectReserved = errors.New("an effect on this resource is in flight or uncertain")
	// ErrCleanupPending refuses to finalize an obligation with a pending link.
	ErrCleanupPending = errors.New("cleanup obligation has pending resources")
	errInvalidCleanup = errors.New("invalid cleanup record")
)

// Cleanup resource kinds and actions, as in schema v14.
const (
	ResourceController      = "controller"
	ResourceProcess         = "process"
	ResourceLaunchAttempt   = "launch_attempt"
	ResourceReservation     = "reservation"
	ResourceNativeSession   = "native_session"
	ResourceCapturedCreator = "captured_creator"
	ResourceInspection      = "inspection"
	// ResourceDispositionRequest is an archive or delete request that has no
	// exact conversation to act on (no store scope or no locator). It owns
	// nothing and fences nothing: it exists so the obligation can report the
	// request as not performed, with its reason.
	ResourceDispositionRequest = "native_disposition_request"

	ActionStop    = "stop"
	ActionSettle  = "settle"
	ActionRetain  = "retain"
	ActionArchive = "archive"
	ActionDelete  = "delete"
)

// irreversibleAction reports actions whose proof stays true for an exact
// identity: a stopped process identity cannot run again, a settled creator
// cannot reopen, a deleted resource cannot return. Archive is reversible and
// retain is a current state, so their links need a proof newer than the link.
func irreversibleAction(action string) bool {
	return action == ActionStop || action == ActionSettle || action == ActionDelete
}

func validResourceKind(kind string) bool {
	switch kind {
	case ResourceController, ResourceProcess, ResourceLaunchAttempt, ResourceReservation, ResourceNativeSession, ResourceCapturedCreator, ResourceInspection, ResourceDispositionRequest:
		return true
	}
	return false
}

func validAction(action string) bool {
	return irreversibleAction(action) || action == ActionRetain || action == ActionArchive
}

func cleanupID(prefix string) string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(raw[:])
}

// nextCleanupSeq allocates the next store-wide cleanup sequence number in the
// caller's transaction.
func nextCleanupSeq(ctx context.Context, tx *sql.Tx) (int64, error) {
	var seq int64
	err := tx.QueryRowContext(ctx, `UPDATE cleanup_sequence SET next=next+1 WHERE singleton=1 RETURNING next-1`).Scan(&seq)
	return seq, err
}

// ensureResourceTx returns the resource with this identity, creating it
// (fenced) when absent.
func ensureResourceTx(ctx context.Context, tx *sql.Tx, kind, identity string) (string, error) {
	if !validResourceKind(kind) || !validText(identity, 4096) {
		return "", errInvalidCleanup
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT resource_id FROM cleanup_resources WHERE kind=? AND identity=?`, kind, identity).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = cleanupID("res_")
	_, err = tx.ExecContext(ctx, `INSERT INTO cleanup_resources(resource_id,kind,identity,updated_at) VALUES(?,?,?,?)`,
		id, kind, identity, time.Now().UTC().Format(time.RFC3339Nano))
	return id, err
}

// linkResourceTx links a resource to an obligation revision with its required
// action. The link is satisfied at once by an existing proof that meets the
// freshness rule; a repeated link is unchanged.
func linkResourceTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64, resourceID, action string) error {
	if !validAction(action) {
		return errInvalidCleanup
	}
	seq, err := nextCleanupSeq(ctx, tx)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO obligation_links(control_id,revision,resource_id,required_action,created_seq,updated_at) VALUES(?,?,?,?,?,?)`,
		controlID, revision, resourceID, action, seq, now)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n > 0 {
		// A new obligation taking the resource fences it again, whatever an
		// earlier release cleared.
		if _, err := tx.ExecContext(ctx, `UPDATE cleanup_resources SET fence=1,updated_at=? WHERE resource_id=?`, now, resourceID); err != nil {
			return err
		}
	}
	if n, _ := result.RowsAffected(); n == 0 {
		// A repeated link is unchanged; the same resource under another action
		// in the same revision is a conflict, never silently ignored.
		var existing string
		if err := tx.QueryRowContext(ctx, `SELECT required_action FROM obligation_links WHERE control_id=? AND revision=? AND resource_id=?`,
			controlID, revision, resourceID).Scan(&existing); err != nil {
			return err
		}
		if existing != action {
			return ErrCommandConflict
		}
		return nil
	}
	// Only an irreversible proof can predate the link; a reversible action
	// needs an observation started after it.
	if irreversibleAction(action) {
		return satisfyLinksTx(ctx, tx, resourceID, action)
	}
	return nil
}

// eligibleProof selects proofs that may satisfy a link: fresh enough for the
// link (any proof for an irreversible action, otherwise one observed after
// the link), and, for a reversible action, not older than an effect on the
// same resource and action that is still in flight or uncertain.
const eligibleProof = `p.resource_id=obligation_links.resource_id AND p.action=obligation_links.required_action
 AND (?1 OR (p.observed_seq > obligation_links.created_seq AND NOT EXISTS (SELECT 1 FROM cleanup_attempts e
   WHERE e.resource_id=p.resource_id AND e.action=p.action AND e.mode='effect' AND e.state IN ('in_flight','uncertain')
   AND e.started_seq > p.observed_seq)))`

// satisfyLinksTx marks pending links of a resource and action satisfied by
// the newest eligible proof.
func satisfyLinksTx(ctx context.Context, tx *sql.Tx, resourceID, action string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := tx.ExecContext(ctx, `UPDATE obligation_links SET disposition='satisfied',updated_at=?2,
 satisfied_by_proof_id=(SELECT p.proof_id FROM resource_proofs p WHERE `+eligibleProof+` ORDER BY p.observed_seq DESC LIMIT 1)
 WHERE resource_id=?3 AND required_action=?4 AND disposition='pending'
 AND EXISTS (SELECT 1 FROM resource_proofs p WHERE `+eligibleProof+`)`,
		irreversibleAction(action), now, resourceID, action)
	return err
}

// revisionOutcomeTx is the outcome of a revision with no pending link:
// partial when an operator closed any link as unresolved (D9), or when a
// requested effect could not be performed; otherwise cleaned. Every
// finalization path uses it.
func revisionOutcomeTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64, effectUnsupported bool) (string, error) {
	// An operator-closed link (D9) or an archive or delete that definitely
	// did not happen leaves the revision partial.
	var closed int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM obligation_links WHERE control_id=? AND revision=? AND disposition IN ('unresolved_by_operator','not_performed')`,
		controlID, revision).Scan(&closed); err != nil {
		return "", err
	}
	if closed != 0 || effectUnsupported {
		return "partial", nil
	}
	return "cleaned", nil
}

// CleanupAttempt is one try at a resource: an effect or an observation.
type CleanupAttempt struct {
	ID, ResourceID, Action, Mode, State string
	StartedSeq                          int64
}

// BeginAttempt records an attempt before any native call. An effect is
// refused while an earlier effect on the same resource and action is in
// flight or uncertain; observations are always allowed.
func (s *Store) BeginAttempt(ctx context.Context, resourceID, action, mode string) (CleanupAttempt, error) {
	if !validAction(action) || (mode != "effect" && mode != "observation") {
		return CleanupAttempt{}, errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CleanupAttempt{}, err
	}
	defer tx.Rollback()
	seq, err := nextCleanupSeq(ctx, tx)
	if err != nil {
		return CleanupAttempt{}, err
	}
	attempt := CleanupAttempt{ID: cleanupID("att_"), ResourceID: resourceID, Action: action, Mode: mode, State: "in_flight", StartedSeq: seq}
	_, err = tx.ExecContext(ctx, `INSERT INTO cleanup_attempts(attempt_id,resource_id,action,mode,state,started_seq,started_at) VALUES(?,?,?,?,'in_flight',?,?)`,
		attempt.ID, resourceID, action, mode, seq, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		if mode == "effect" && isUnique(err) {
			return CleanupAttempt{}, ErrEffectReserved
		}
		return CleanupAttempt{}, err
	}
	return attempt, tx.Commit()
}

// FinishAttempt records an attempt's outcome: succeeded, failed or
// uncertain. A succeeded attempt that proves its action records the proof,
// ordered by the attempt's start, and satisfies every link it is fresh for.
// An uncertain effect stays reserved until an observation proves the action.
func (s *Store) FinishAttempt(ctx context.Context, attemptID, state string, proves bool, evidence json.RawMessage) error {
	if (state != "succeeded" && state != "failed" && state != "uncertain") || (proves && state != "succeeded") || !json.Valid(evidence) {
		return errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var resourceID, action, mode, current string
	var seq int64
	err = tx.QueryRowContext(ctx, `SELECT resource_id,action,mode,state,started_seq FROM cleanup_attempts WHERE attempt_id=?`, attemptID).Scan(&resourceID, &action, &mode, &current, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if current != "in_flight" {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE cleanup_attempts SET state=?,ended_at=?,evidence_json=? WHERE attempt_id=?`, state, now, string(evidence), attemptID); err != nil {
		return err
	}
	if proves {
		if _, err := tx.ExecContext(ctx, `INSERT INTO resource_proofs(proof_id,resource_id,action,attempt_id,observed_seq,evidence_json,observed_at) VALUES(?,?,?,?,?,?,?)`,
			cleanupID("prf_"), resourceID, action, attemptID, seq, string(evidence), now); err != nil {
			return err
		}
		// A proof settles only uncertain effects that started before the
		// proving attempt did: an older observation says nothing about a
		// newer effect.
		if _, err := tx.ExecContext(ctx, `UPDATE cleanup_attempts SET state='succeeded',ended_at=? WHERE resource_id=? AND action=? AND mode='effect' AND state='uncertain' AND started_seq < ?`,
			now, resourceID, action, seq); err != nil {
			return err
		}
		if err := satisfyLinksTx(ctx, tx, resourceID, action); err != nil {
			return err
		}
		// An archive or delete proof moves its ownership row in the same
		// transaction, under each claim's CAS.
		if err := resolveProvedDispositionsTx(ctx, tx, resourceID, action, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CleanupLink is one obligation revision's requirement on a resource.
type CleanupLink struct {
	ControlID, ResourceID, Kind, Identity, Action, Disposition string
	Revision                                                   int64
}

// ObligationLinks lists a control revision's links with their resources.
func (s *Store) ObligationLinks(ctx context.Context, controlID string, revision int64) ([]CleanupLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT l.control_id,l.revision,l.resource_id,r.kind,r.identity,l.required_action,l.disposition
 FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id WHERE l.control_id=? AND l.revision=? ORDER BY l.created_seq`, controlID, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []CleanupLink
	for rows.Next() {
		var link CleanupLink
		if err := rows.Scan(&link.ControlID, &link.Revision, &link.ResourceID, &link.Kind, &link.Identity, &link.Action, &link.Disposition); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

// LinkResource links a resource (created fenced if new) to an open
// obligation revision.
func (s *Store) LinkResource(ctx context.Context, controlID string, revision int64, kind, identity, action string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := requireOpenRevisionTx(ctx, tx, controlID, revision); err != nil {
		return "", err
	}
	resourceID, err := ensureResourceTx(ctx, tx, kind, identity)
	if err != nil {
		return "", err
	}
	if err := linkResourceTx(ctx, tx, controlID, revision, resourceID, action); err != nil {
		return "", err
	}
	return resourceID, tx.Commit()
}

func requireOpenRevisionTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64) error {
	var outcome sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT outcome FROM obligation_results WHERE control_id=? AND revision=?`, controlID, revision).Scan(&outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if outcome.Valid {
		return ErrPhase
	}
	return nil
}

// FinalizeObligation ends a revision once none of its links is pending, in
// one transaction with that check: cleaned when every link is satisfied or
// transferred, partial when an operator closed one as unresolved.
func (s *Store) FinalizeObligation(ctx context.Context, controlID string, revision int64, result json.RawMessage) (string, error) {
	if !json.Valid(result) {
		return "", errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := requireOpenRevisionTx(ctx, tx, controlID, revision); err != nil {
		return "", err
	}
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM obligation_links WHERE control_id=? AND revision=? AND disposition='pending'`,
		controlID, revision).Scan(&pending); err != nil {
		return "", err
	}
	if pending != 0 {
		return "", ErrCleanupPending
	}
	outcome, err := revisionOutcomeTx(ctx, tx, controlID, revision, false)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE obligation_results SET outcome=?,result_json=?,finalized_at=? WHERE control_id=? AND revision=?`,
		outcome, string(result), now, controlID, revision); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE binding_controls SET state='final',pending_reason=NULL,updated_at=? WHERE control_id=? AND current_revision=? AND state='pending'`,
		now, controlID, revision); err != nil {
		return "", err
	}
	if err := reevaluateRevisionFencesTx(ctx, tx, controlID, revision); err != nil {
		return "", err
	}
	return outcome, tx.Commit()
}

// CloseUnresolvedConfirmation is the exact confirmation an operator gives.
const CloseUnresolvedConfirmation = "close-unresolved"

// CloseUnresolved closes exactly one link of an open obligation revision as
// unresolved by the operator (D9). Sibling and newer obligations linked to
// the same resource are untouched; the resource keeps its fence. A replay of
// the same close is stable; a stale revision is refused.
func (s *Store) CloseUnresolved(ctx context.Context, controlID string, revision int64, resourceID, confirmation string) error {
	if confirmation != CloseUnresolvedConfirmation {
		return errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT current_revision FROM binding_controls WHERE control_id=?`, controlID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if current != revision {
		return ErrRevision
	}
	var disposition string
	err = tx.QueryRowContext(ctx, `SELECT disposition FROM obligation_links WHERE control_id=? AND revision=? AND resource_id=?`, controlID, revision, resourceID).Scan(&disposition)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	switch disposition {
	case "unresolved_by_operator":
		return nil
	case "pending":
	default:
		return ErrPhase
	}
	if err := requireOpenRevisionTx(ctx, tx, controlID, revision); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE obligation_links SET disposition='unresolved_by_operator',closed_at=?,close_confirmation=?,updated_at=?
 WHERE control_id=? AND revision=? AND resource_id=?`, now, confirmation, now, controlID, revision, resourceID); err != nil {
		return err
	}
	// D9 retains the fence for good: it is enforced, not assumed.
	if _, err := tx.ExecContext(ctx, `UPDATE cleanup_resources SET fence=1,updated_at=? WHERE resource_id=?`, now, resourceID); err != nil {
		return err
	}
	return tx.Commit()
}

// ResourceFenced reports whether an identity has a fenced cleanup resource:
// adoption (acquire, enroll, attach) of it is refused, for every scope.
func (s *Store) ResourceFenced(ctx context.Context, kind, identity string) (bool, error) {
	var fenced int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM cleanup_resources WHERE kind=? AND identity=? AND fence=1`, kind, identity).Scan(&fenced)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// LateCreator is a handle a cut-off command obtained after its cutoff.
type LateCreator struct {
	CoveringControls []string // open obligations it was linked to
	ResourceID       string
	Recorded         bool // true when only late evidence was recorded
}

// RegisterLateCreator records a handle obtained by a cut-off command. In one
// transaction with finalization's check, it becomes a fenced resource linked
// (with the given action) to every open obligation whose link to that
// command's captured creator is still pending (a D9-closed link no longer
// covers it); if no obligation covers it, the resource is still
// created, fenced, and recorded as late evidence: the caller stops it by exact
// identity, and no final result is rewritten.
func (s *Store) RegisterLateCreator(ctx context.Context, commandID, kind, identity, action string, evidence json.RawMessage) (LateCreator, error) {
	if !json.Valid(evidence) {
		return LateCreator{}, errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LateCreator{}, err
	}
	defer tx.Rollback()
	resourceID, err := ensureResourceTx(ctx, tx, kind, identity)
	if err != nil {
		return LateCreator{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT l.control_id,l.revision FROM obligation_links l
 JOIN cleanup_resources r ON r.resource_id=l.resource_id
 JOIN obligation_results o ON o.control_id=l.control_id AND o.revision=l.revision
 WHERE r.kind='captured_creator' AND r.identity=? AND l.disposition='pending' AND o.outcome IS NULL`, commandID)
	if err != nil {
		return LateCreator{}, err
	}
	type open struct {
		control  string
		revision int64
	}
	var covering []open
	for rows.Next() {
		var item open
		if err := rows.Scan(&item.control, &item.revision); err != nil {
			rows.Close()
			return LateCreator{}, err
		}
		covering = append(covering, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return LateCreator{}, err
	}
	late := LateCreator{ResourceID: resourceID}
	for _, item := range covering {
		if err := linkResourceTx(ctx, tx, item.control, item.revision, resourceID, action); err != nil {
			return LateCreator{}, err
		}
		late.CoveringControls = append(late.CoveringControls, item.control)
	}
	if len(covering) == 0 {
		late.Recorded = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO late_evidence(evidence_id,resource_id,kind,evidence_json,action,received_at) VALUES(?,?,?,?,?,?)`,
			cleanupID("evd_"), resourceID, kind, string(evidence), action, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return LateCreator{}, err
		}
	}
	return late, tx.Commit()
}

// ResourceProved reports whether a resource has a proof of an action.
func (s *Store) ResourceProved(ctx context.Context, resourceID, action string) (bool, error) {
	var found int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM resource_proofs WHERE resource_id=? AND action=? LIMIT 1`, resourceID, action).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// LateResource is a late handle that no open obligation covered.
type LateResource struct{ ResourceID, Kind, Identity, Action string }

// UnprovedLateResources lists late handles whose action has no proof yet:
// the coordinator retries them on every pass and across restarts.
func (s *Store) UnprovedLateResources(ctx context.Context) ([]LateResource, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT e.resource_id,r.kind,r.identity,e.action FROM late_evidence e JOIN cleanup_resources r ON r.resource_id=e.resource_id
 WHERE NOT EXISTS (SELECT 1 FROM resource_proofs p WHERE p.resource_id=e.resource_id AND p.action=e.action) ORDER BY e.resource_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var late []LateResource
	for rows.Next() {
		var item LateResource
		if err := rows.Scan(&item.ResourceID, &item.Kind, &item.Identity, &item.Action); err != nil {
			return nil, err
		}
		late = append(late, item)
	}
	return late, rows.Err()
}

// SettleInterruptedAttempts ends the attempts a previous manager run left in
// flight; none can still be running. A stop re-verifies its exact identity
// before every signal, so an interrupted stop is failed and may be retried;
// any other interrupted effect is uncertain, so only an observation may
// follow it. It runs at startup, before any cleanup.
func (s *Store) SettleInterruptedAttempts(ctx context.Context) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `UPDATE cleanup_attempts SET ended_at=?,
 state=CASE WHEN action='stop' OR mode='observation' THEN 'failed' ELSE 'uncertain' END WHERE state='in_flight'`, now)
	return err
}

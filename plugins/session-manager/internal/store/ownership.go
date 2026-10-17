package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// P3b B4: one exact ownership row per native conversation, keyed by
// adapter, durable store scope and locator. Every managed claim, every
// archive or delete admission and the cleanup fence check serialize on it.

var (
	// ErrResourceFenced refuses adopting a conversation that a disposition
	// holds, that a cleanup fence retains, or that is archived or deleted.
	ErrResourceFenced = errors.New("native_resource_fenced")
	// ErrOwnershipNotRecorded refuses archive or delete of a conversation
	// created before P3b recorded its ownership.
	ErrOwnershipNotRecorded = errors.New("ownership_not_recorded_before_p3b")
	// ErrStoreScopeUnknown refuses archive or delete of a binding whose
	// durable native store was never recorded.
	ErrStoreScopeUnknown = errors.New("native_store_scope_unknown")
	// ErrWorkerNotProvedStopped refuses a disposition effect while any worker
	// prerequisite is unproved, including one an operator closed (D9).
	ErrWorkerNotProvedStopped = errors.New("the worker is not proved stopped")
)

// Ownership states, as in schema v14.
const (
	OwnershipOwned     = "owned"
	OwnershipReleased  = "released"
	OwnershipArchiving = "archiving"
	OwnershipArchived  = "archived"
	OwnershipDeleting  = "deleting"
	OwnershipDeleted   = "deleted"
)

// Ownership is one conversation's exact ownership row.
type Ownership struct {
	AdapterID, StoreScope, Locator string
	State, BindingID               string
	Revision                       int64
	ClaimControlID                 string
	ClaimRevision                  int64
}

// NativeSessionIdentity is the cleanup resource identity of a native
// conversation: the same exact key as its ownership row.
func NativeSessionIdentity(adapterID, storeScope, locator string) string {
	return adapterID + "|" + storeScope + "|" + locator
}

// snapshotStore reads the durable native store a binding's profile
// snapshot recorded at creation; empty when none was.
func snapshotStore(snapshot json.RawMessage) string {
	var captured struct {
		NativeStore string `json:"native_store"`
	}
	_ = json.Unmarshal(snapshot, &captured)
	return captured.NativeStore
}

func getOwnershipTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, adapterID, storeScope, locator string) (Ownership, bool, error) {
	var o Ownership
	var control sql.NullString
	var revision sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT adapter_id,store_scope,locator,state,binding_id,revision,claim_control_id,claim_revision
 FROM native_ownerships WHERE adapter_id=? AND store_scope=? AND locator=?`, adapterID, storeScope, locator).
		Scan(&o.AdapterID, &o.StoreScope, &o.Locator, &o.State, &o.BindingID, &o.Revision, &control, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Ownership{}, false, nil
	}
	if err != nil {
		return Ownership{}, false, err
	}
	o.ClaimControlID, o.ClaimRevision = control.String, revision.Int64
	return o, true, nil
}

// OwnershipOf returns a binding's conversation ownership row, if it has one.
func (s *Store) OwnershipOf(ctx context.Context, bindingID string) (Ownership, bool, error) {
	b, err := s.Get(ctx, bindingID)
	if err != nil {
		return Ownership{}, false, err
	}
	scope := snapshotStore(b.ProfileSnapshot)
	if scope == "" || b.NativeLocator == "" {
		return Ownership{}, false, nil
	}
	return getOwnershipTx(ctx, s.db, b.AdapterID, scope, b.NativeLocator)
}

func recordOwnershipHistoryTx(ctx context.Context, tx *sql.Tx, o Ownership, from, to, controlID string, controlRevision int64, now string) error {
	var control, revision any
	if controlID != "" {
		control, revision = controlID, controlRevision
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO native_ownership_history(adapter_id,store_scope,locator,from_state,to_state,binding_id,control_id,control_revision,revision,recorded_at)
 VALUES(?,?,?,?,?,?,?,?,?,?)`, o.AdapterID, o.StoreScope, o.Locator, nullableText(from), to, o.BindingID, control, revision, o.Revision, now)
	return err
}

// resourceFencedTx reports whether a native conversation's cleanup
// resource is fenced, within the caller's transaction.
func resourceFencedTx(ctx context.Context, tx *sql.Tx, identity string) (bool, error) {
	var found int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM cleanup_resources WHERE kind='native_session' AND identity=? AND fence=1`, identity).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// claimOwnershipTx claims a binding's exact conversation for managed use,
// in the transaction that persists the binding's locator or reserves its
// acquisition. A binding without a recorded store scope is not tracked
// (created before P3b recorded scopes). The same binding re-claims
// idempotently; a released conversation passes to a successor, recorded
// in history; anything held, archived, deleted or fenced is refused.
func claimOwnershipTx(ctx context.Context, tx *sql.Tx, b Binding, locator string) error {
	scope := snapshotStore(b.ProfileSnapshot)
	if scope == "" || locator == "" {
		return nil
	}
	o, found, err := getOwnershipTx(ctx, tx, b.AdapterID, scope, locator)
	if err != nil {
		return err
	}
	// The fence is checked first: idempotence never bypasses it.
	if fenced, err := resourceFencedTx(ctx, tx, NativeSessionIdentity(b.AdapterID, scope, locator)); err != nil {
		return err
	} else if fenced {
		return ErrResourceFenced
	}
	if found && o.State == OwnershipOwned && o.BindingID == b.ID {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if !found {
		o = Ownership{AdapterID: b.AdapterID, StoreScope: scope, Locator: locator, State: OwnershipOwned, BindingID: b.ID, Revision: 1}
		if _, err := tx.ExecContext(ctx, `INSERT INTO native_ownerships(adapter_id,store_scope,locator,state,binding_id,revision,updated_at) VALUES(?,?,?,'owned',?,1,?)`,
			o.AdapterID, o.StoreScope, o.Locator, o.BindingID, now); err != nil {
			return err
		}
		return recordOwnershipHistoryTx(ctx, tx, o, "", OwnershipOwned, "", 0, now)
	}
	switch o.State {
	case OwnershipOwned:
		return ErrIdentity // another binding owns it
	case OwnershipReleased:
	default:
		return ErrResourceFenced
	}
	if _, err := tx.ExecContext(ctx, `UPDATE native_ownerships SET state='owned',binding_id=?,revision=revision+1,updated_at=?
 WHERE adapter_id=? AND store_scope=? AND locator=? AND revision=? AND state='released'`, b.ID, now, o.AdapterID, o.StoreScope, o.Locator, o.Revision); err != nil {
		return err
	}
	o.BindingID, o.Revision = b.ID, o.Revision+1
	return recordOwnershipHistoryTx(ctx, tx, o, OwnershipReleased, OwnershipOwned, "", 0, now)
}

// dispositionTargetTx resolves the exact conversation a removal disposes
// of, refusing archive or delete when its scope or ownership is unknown.
func dispositionTargetTx(ctx context.Context, tx *sql.Tx, b Binding) (Ownership, error) {
	scope := snapshotStore(b.ProfileSnapshot)
	if scope == "" {
		return Ownership{}, ErrStoreScopeUnknown
	}
	if b.NativeLocator == "" {
		return Ownership{}, ErrOwnershipNotRecorded
	}
	o, found, err := getOwnershipTx(ctx, tx, b.AdapterID, scope, b.NativeLocator)
	if err != nil {
		return Ownership{}, err
	}
	if !found {
		return Ownership{}, ErrOwnershipNotRecorded
	}
	return o, nil
}

// claimDispositionTx moves an ownership row from its current state (owned
// by this binding, released, or archived for a delete) into archiving or
// deleting for one obligation revision, under a CAS on its revision. The
// replaced state, owner and adoptability are kept for a definite no-effect.
func claimDispositionTx(ctx context.Context, tx *sql.Tx, o Ownership, bindingID, action, controlID string, revision int64, expectedRevision *int64, now string) error {
	if expectedRevision != nil && o.Revision != *expectedRevision {
		return ErrRevision
	}
	allowed := (o.State == OwnershipOwned && o.BindingID == bindingID) || o.State == OwnershipReleased || (o.State == OwnershipArchived && action == ActionDelete)
	if !allowed {
		return ErrResourceFenced
	}
	to := OwnershipArchiving
	if action == ActionDelete {
		to = OwnershipDeleting
	}
	fence, err := resourceFencedTx(ctx, tx, NativeSessionIdentity(o.AdapterID, o.StoreScope, o.Locator))
	if err != nil {
		return err
	}
	priorFence := 0
	if fence {
		priorFence = 1
	}
	result, err := tx.ExecContext(ctx, `UPDATE native_ownerships SET state=?,claim_control_id=?,claim_revision=?,prior_state=?,prior_binding_id=?,prior_fence=?,prior_revision=?,
 revision=revision+1,updated_at=? WHERE adapter_id=? AND store_scope=? AND locator=? AND revision=?`,
		to, controlID, revision, o.State, o.BindingID, priorFence, o.Revision, now, o.AdapterID, o.StoreScope, o.Locator, o.Revision)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrRevision
	}
	from := o.State
	o.State, o.Revision = to, o.Revision+1
	return recordOwnershipHistoryTx(ctx, tx, o, from, to, controlID, revision, now)
}

// fenceClearableTx reports whether a native conversation's fence may be
// cleared: no link on it was closed by an operator (a D9 fence is kept for
// good), and no obligation other than the excepted revision still waits on
// it. Every fence-clearing path checks it.
func fenceClearableTx(ctx context.Context, tx *sql.Tx, resourceID, exceptControl string, exceptRevision int64) (bool, error) {
	var blockers int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM obligation_links WHERE resource_id=? AND
 (disposition='unresolved_by_operator' OR (disposition='pending' AND NOT (control_id=? AND revision=?)))`,
		resourceID, exceptControl, exceptRevision).Scan(&blockers)
	return blockers == 0, err
}

// releaseKeptTx finishes a keep: the retain link is satisfied by the exact
// handback, the binding's ownership becomes released, and the fence is
// cleared only when nothing else holds the conversation. It runs in the
// removal's finishing transaction.
func releaseKeptTx(ctx context.Context, tx *sql.Tx, b Binding, controlID string, revision int64, now string) error {
	scope := snapshotStore(b.ProfileSnapshot)
	if scope == "" || b.NativeLocator == "" {
		return nil
	}
	identity := NativeSessionIdentity(b.AdapterID, scope, b.NativeLocator)
	var resourceID string
	err := tx.QueryRowContext(ctx, `SELECT r.resource_id FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND r.kind='native_session' AND r.identity=? AND l.required_action='retain' AND l.disposition='pending'`,
		controlID, revision, identity).Scan(&resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	seq, err := nextCleanupSeq(ctx, tx)
	if err != nil {
		return err
	}
	// The evidence says what actually happened: an exact handback only when
	// the old worker is proved stopped; otherwise kept, fenced, and why.
	proved := true
	if err := requirePrerequisitesProvedTx(ctx, tx, controlID, revision); errors.Is(err, ErrWorkerNotProvedStopped) {
		proved = false
	} else if err != nil {
		return err
	}
	facts := map[string]string{"retained_by": "exact handback", "binding_id": b.ID}
	if !proved {
		facts = map[string]string{"retained_by": "kept, fenced", "reason": "old worker not proved stopped", "binding_id": b.ID}
	}
	evidence, _ := json.Marshal(facts)
	if _, err := tx.ExecContext(ctx, `INSERT INTO resource_proofs(proof_id,resource_id,action,observed_seq,evidence_json,observed_at) VALUES(?,?,'retain',?,?,?)`,
		cleanupID("prf_"), resourceID, seq, string(evidence), now); err != nil {
		return err
	}
	if err := satisfyLinksTx(ctx, tx, resourceID, ActionRetain); err != nil {
		return err
	}
	// An unproved old worker (a D9-closed controller, process or creator)
	// means the handback is not safe: the conversation stays kept but owned
	// by the removed binding and fenced, so no successor can adopt it.
	if !proved {
		return nil
	}
	o, found, err := getOwnershipTx(ctx, tx, b.AdapterID, scope, b.NativeLocator)
	if err != nil {
		return err
	}
	if found && o.State == OwnershipOwned && o.BindingID == b.ID {
		if _, err := tx.ExecContext(ctx, `UPDATE native_ownerships SET state='released',revision=revision+1,updated_at=? WHERE adapter_id=? AND store_scope=? AND locator=? AND revision=?`,
			now, o.AdapterID, o.StoreScope, o.Locator, o.Revision); err != nil {
			return err
		}
		o.Revision++
		if err := recordOwnershipHistoryTx(ctx, tx, o, OwnershipOwned, OwnershipReleased, controlID, revision, now); err != nil {
			return err
		}
	}
	return reevaluateFenceTx(ctx, tx, resourceID, b.AdapterID, scope, b.NativeLocator)
}

// reevaluateFenceTx clears a native conversation's fence when it is
// released and nothing blocks it any more: no pending link of any
// obligation and no operator-closed link. It is called whenever a
// blocker finishes, never clears a D9 fence, and is idempotent.
func reevaluateFenceTx(ctx context.Context, tx *sql.Tx, resourceID, adapterID, scope, locator string) error {
	o, found, err := getOwnershipTx(ctx, tx, adapterID, scope, locator)
	if err != nil || !found || o.State != OwnershipReleased {
		return err
	}
	clearable, err := fenceClearableTx(ctx, tx, resourceID, "", 0)
	if err != nil || !clearable {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE cleanup_resources SET fence=0,updated_at=? WHERE resource_id=?`, time.Now().UTC().Format(time.RFC3339Nano), resourceID)
	return err
}

// resolveDispositionTx applies a disposition's final evidence to its
// ownership row under the claim CAS, in the transaction that records it: a
// proof moves archiving to archived or deleting to deleted; a definite
// no-effect restores the prior state, owner and adoptability at a fresh
// revision. A stale claim (a newer owner or revision) changes nothing.
func resolveDispositionTx(ctx context.Context, tx *sql.Tx, identity, controlID string, revision int64, proved bool, now string) error {
	var adapterID, scope, locator string
	if err := tx.QueryRowContext(ctx, `SELECT adapter_id,store_scope,locator FROM native_ownerships WHERE claim_control_id=? AND claim_revision=?
 AND adapter_id||'|'||store_scope||'|'||locator=?`, controlID, revision, identity).Scan(&adapterID, &scope, &locator); errors.Is(err, sql.ErrNoRows) {
		return nil // the claim was superseded; the evidence stays evidence only
	} else if err != nil {
		return err
	}
	var state, priorState, priorBinding string
	var current int64
	var priorFence int
	if err := tx.QueryRowContext(ctx, `SELECT state,revision,COALESCE(prior_state,''),COALESCE(prior_binding_id,''),COALESCE(prior_fence,1)
 FROM native_ownerships WHERE adapter_id=? AND store_scope=? AND locator=?`, adapterID, scope, locator).Scan(&state, &current, &priorState, &priorBinding, &priorFence); err != nil {
		return err
	}
	if state != OwnershipArchiving && state != OwnershipDeleting {
		return nil
	}
	o := Ownership{AdapterID: adapterID, StoreScope: scope, Locator: locator, BindingID: priorBinding, Revision: current + 1}
	if proved {
		to := OwnershipArchived
		if state == OwnershipDeleting {
			to = OwnershipDeleted
		}
		if _, err := tx.ExecContext(ctx, `UPDATE native_ownerships SET state=?,revision=revision+1,updated_at=? WHERE adapter_id=? AND store_scope=? AND locator=? AND revision=?`,
			to, now, adapterID, scope, locator, current); err != nil {
			return err
		}
		return recordOwnershipHistoryTx(ctx, tx, o, state, to, controlID, revision, now)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE native_ownerships SET state=?,binding_id=?,claim_control_id=NULL,claim_revision=NULL,revision=revision+1,updated_at=?
 WHERE adapter_id=? AND store_scope=? AND locator=? AND revision=?`, priorState, priorBinding, now, adapterID, scope, locator, current); err != nil {
		return err
	}
	if err := recordOwnershipHistoryTx(ctx, tx, o, state, priorState, controlID, revision, now); err != nil {
		return err
	}
	if priorState == OwnershipReleased && priorFence == 0 {
		var resourceID string
		if err := tx.QueryRowContext(ctx, `SELECT resource_id FROM cleanup_resources WHERE kind='native_session' AND identity=?`, identity).Scan(&resourceID); err != nil {
			return err
		}
		return reevaluateFenceTx(ctx, tx, resourceID, adapterID, scope, locator)
	}
	return nil
}

// RecordDispositionNoEffect records a disposition's definite no effect: its
// link becomes not_performed (final), and in the same transaction the
// ownership row's prior state, owner and adoptability come back at a fresh
// revision under the claim CAS.
func (s *Store) RecordDispositionNoEffect(ctx context.Context, controlID string, revision int64, resourceID string, evidence json.RawMessage) error {
	return s.RecordDispositionEffectNoEffect(ctx, controlID, revision, resourceID, "", evidence)
}

// RecordDispositionEffectNoEffect is RecordDispositionNoEffect that also
// finishes the effect attempt as failed in the same transaction, so no
// crash window lets another effect start between the two.
func (s *Store) RecordDispositionEffectNoEffect(ctx context.Context, controlID string, revision int64, resourceID, attemptID string, evidence json.RawMessage) error {
	if !json.Valid(evidence) {
		return errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if attemptID != "" {
		result, err := tx.ExecContext(ctx, `UPDATE cleanup_attempts SET state='failed',ended_at=?,evidence_json=? WHERE attempt_id=? AND state='in_flight' AND mode='effect'`,
			time.Now().UTC().Format(time.RFC3339Nano), string(evidence), attemptID)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return ErrPhase
		}
	}
	var identity string
	if err := tx.QueryRowContext(ctx, `SELECT identity FROM cleanup_resources WHERE resource_id=? AND kind='native_session'`, resourceID).Scan(&identity); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE obligation_links SET disposition='not_performed',updated_at=? WHERE control_id=? AND revision=? AND resource_id=?
 AND disposition='pending' AND required_action IN ('archive','delete')`, now, controlID, revision, resourceID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrPhase
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO late_evidence(evidence_id,resource_id,control_id,kind,evidence_json,action,received_at) VALUES(?,?,?,'not_performed',?,'disposition',?)`,
		cleanupID("evd_"), resourceID, controlID, string(evidence), now); err != nil {
		return err
	}
	if err := resolveDispositionTx(ctx, tx, identity, controlID, revision, false, now); err != nil {
		return err
	}
	return tx.Commit()
}

// resolveProvedDispositionsTx moves the ownership rows of archive or delete
// links a proof just satisfied, under each link's claim CAS.
func resolveProvedDispositionsTx(ctx context.Context, tx *sql.Tx, resourceID, action, now string) error {
	if action != ActionArchive && action != ActionDelete {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT l.control_id,l.revision,r.identity FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.resource_id=? AND r.kind='native_session' AND l.required_action=? AND l.disposition='satisfied'`, resourceID, action)
	if err != nil {
		return err
	}
	type satisfied struct {
		control, identity string
		revision          int64
	}
	var links []satisfied
	for rows.Next() {
		var item satisfied
		if err := rows.Scan(&item.control, &item.revision, &item.identity); err != nil {
			rows.Close()
			return err
		}
		links = append(links, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, link := range links {
		if err := resolveDispositionTx(ctx, tx, link.identity, link.control, link.revision, true, now); err != nil {
			return err
		}
	}
	return nil
}

// Conversation dispositions a removal may request.
const (
	ConversationKeep    = "keep"
	ConversationArchive = "archive"
	ConversationDelete  = "delete"
)

// RequestedConversation reads a removal's requested disposition from its
// options: `conversation` (worker.remove v2), or P3a's boolean
// `delete_native_session`. Keep is the default.
func RequestedConversation(options json.RawMessage) string {
	var requested struct {
		Conversation        string `json:"conversation"`
		DeleteNativeSession bool   `json:"delete_native_session"`
	}
	_ = json.Unmarshal(options, &requested)
	switch {
	case requested.Conversation == ConversationArchive || requested.Conversation == ConversationDelete:
		return requested.Conversation
	case requested.DeleteNativeSession:
		return ConversationDelete
	}
	return ConversationKeep
}

// DispositionCandidate reports whether a route has a candidate native
// archive or delete (B4 §4). Claude and Copilot are deferred by the owner;
// OpenCode has no archive API.
func DispositionCandidate(adapterID, conversation string) bool {
	switch adapterID {
	case "codex-app-server":
		return conversation == ConversationArchive || conversation == ConversationDelete
	case "opencode-service":
		return conversation == ConversationDelete
	}
	return false
}

// SetDispositionSupport registers which candidate dispositions are verified
// for production use. A candidate stays unsupported until an owner-approved
// disposable probe verifies its proof on the pinned version; until then a
// requested archive or delete keeps the conversation and is refused by name,
// so no unprovable native effect is ever sent.
func (s *Store) SetDispositionSupport(supported func(adapterID, conversation string) bool) {
	s.workMu.Lock()
	s.dispositionSupport = supported
	s.workMu.Unlock()
}

func (s *Store) dispositionSupported(adapterID, conversation string) bool {
	s.workMu.Lock()
	supported := s.dispositionSupport
	s.workMu.Unlock()
	return supported != nil && DispositionCandidate(adapterID, conversation) && supported(adapterID, conversation)
}

// DispositionRefusal names why a requested archive or delete of a binding's
// conversation is not performed, or returns "" when it can be.
func (s *Store) DispositionRefusal(b Binding, conversation string) string {
	return dispositionRefusal(b, conversation, s.dispositionSupported)
}

func dispositionRefusal(b Binding, conversation string, supported func(string, string) bool) string {
	switch {
	case conversation == ConversationKeep:
		return ""
	case !supported(b.AdapterID, conversation):
		if conversation == ConversationArchive {
			return "native_archive_unsupported"
		}
		return "native_delete_unsupported"
	case snapshotStore(b.ProfileSnapshot) == "":
		return ErrStoreScopeUnknown.Error()
	case b.NativeLocator == "":
		return "native_locator_unknown"
	}
	return ""
}

// linkConversationTx links a removal revision to its exact conversation:
// retain for keep (or for a refused archive or delete, which keeps it), or
// archive or delete with the ownership claim in the same transaction.
func linkConversationTx(ctx context.Context, tx *sql.Tx, b Binding, controlID string, revision int64, conversation string, expectedOwnership *int64, supported func(string, string) bool, now string) error {
	scope := snapshotStore(b.ProfileSnapshot)
	if scope == "" || b.NativeLocator == "" {
		// No exact conversation to link. A keep needs nothing; a requested
		// archive or delete is journaled as a request that was not performed.
		if conversation == ConversationArchive || conversation == ConversationDelete {
			return linkDispositionRequestTx(ctx, tx, b, controlID, revision, conversation, supported, now)
		}
		return nil
	}
	action := ActionRetain
	if dispositionRefusal(b, conversation, supported) == "" && conversation != ConversationKeep {
		o, err := dispositionTargetTx(ctx, tx, b)
		if errors.Is(err, ErrOwnershipNotRecorded) {
			action = ActionRetain // refused by name at the result; kept
		} else if err != nil {
			return err
		} else {
			action = ActionArchive
			if conversation == ConversationDelete {
				action = ActionDelete
			}
			if err := claimDispositionTx(ctx, tx, o, b.ID, action, controlID, revision, expectedOwnership, now); err != nil {
				return err
			}
		}
	}
	resourceID, err := ensureResourceTx(ctx, tx, ResourceNativeSession, NativeSessionIdentity(b.AdapterID, scope, b.NativeLocator))
	if err != nil {
		return err
	}
	return linkResourceTx(ctx, tx, controlID, revision, resourceID, action)
}

// ControlRevisionHoldID is the hold of one obligation revision: revision 1
// keeps the control's hold, and each upgrade gets its own, because a
// released hold is never reopened.
func ControlRevisionHoldID(controlID string, revision int64) string {
	if revision <= 1 {
		return ControlHoldID(controlID)
	}
	return fmt.Sprintf("%s:r%d", ControlHoldID(controlID), revision)
}

// AdmitDispositionUpgrade adds revision n+1 to a removal whose revision n
// is final, for a confirmed archive or delete of its exact released (or,
// for delete, archived) conversation. The operator's ownership revision is
// compared in this transaction: a successor's adoption or any newer change
// refuses with ErrRevision and claims nothing. Revision n's result and the
// original consume tuple are untouched. A replay with the same request
// returns the upgrade already admitted.
func (s *Store) AdmitDispositionUpgrade(ctx context.Context, controlID string, revision, ownershipRevision int64, conversation string) (BindingControl, bool, error) {
	if conversation != ConversationArchive && conversation != ConversationDelete {
		return BindingControl{}, false, errInvalidControl
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BindingControl{}, false, err
	}
	defer tx.Rollback()
	control, found, err := bindingControlTx(ctx, tx, controlID)
	if err != nil {
		return BindingControl{}, false, err
	}
	if !found || control.Scope != "binding" {
		return BindingControl{}, false, ErrNotFound
	}
	if control.Revision == revision+1 {
		// Replay of this exact upgrade: the request it recorded must match.
		var recorded string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(upgrade_request,'') FROM obligation_results WHERE control_id=? AND revision=?`, controlID, control.Revision).Scan(&recorded); err != nil {
			return BindingControl{}, false, err
		}
		if recorded != upgradeRequest(conversation, ownershipRevision) {
			return BindingControl{}, false, ErrCommandConflict
		}
		return control, true, nil
	}
	if control.Revision != revision {
		return BindingControl{}, false, ErrRevision
	}
	if control.State == "pending" {
		return BindingControl{}, false, ErrPhase
	}
	b, err := getBindingTx(ctx, tx, control.BindingID)
	if err != nil {
		return BindingControl{}, false, err
	}
	if refusal := s.DispositionRefusal(b, conversation); refusal != "" {
		return BindingControl{}, false, fmt.Errorf("%w: %s", ErrPhase, refusal)
	}
	target, err := dispositionTargetTx(ctx, tx, b)
	if err != nil {
		return BindingControl{}, false, err
	}
	// Only a handed-back conversation can be upgraded: one still owned by
	// the removed binding was never released (its old worker is unproved).
	if target.State != OwnershipReleased && !(target.State == OwnershipArchived && conversation == ConversationDelete) {
		return BindingControl{}, false, ErrResourceFenced
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	next := revision + 1
	if _, err := tx.ExecContext(ctx, `INSERT INTO obligation_results(control_id,revision,decision,decided_at,upgrade_request) VALUES(?,?,'admitted',?,?)`,
		controlID, next, now, upgradeRequest(conversation, ownershipRevision)); err != nil {
		return BindingControl{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE binding_controls SET current_revision=?,state='pending',hold_id=?,pending_reason=NULL,updated_at=? WHERE control_id=? AND current_revision=?`,
		next, ControlRevisionHoldID(controlID, next), now, controlID, revision); err != nil {
		return BindingControl{}, false, err
	}
	expected := ownershipRevision
	if err := linkConversationTx(ctx, tx, b, controlID, next, conversation, &expected, s.dispositionSupported, now); err != nil {
		return BindingControl{}, false, err
	}
	control, _, err = bindingControlTx(ctx, tx, controlID)
	if err != nil {
		return BindingControl{}, false, err
	}
	return control, false, tx.Commit()
}

func upgradeRequest(conversation string, ownershipRevision int64) string {
	return fmt.Sprintf("%s@%d", conversation, ownershipRevision)
}

// BeginCleanupConnection records a connection a disposition revision owns
// (a separately launched app-server or serve on the captured store), before
// any launch. It is admitted only while the revision is open and its
// archive or delete link is pending, and it is linked to that revision as an
// inspection creator, so the revision cannot finish cleaned while its
// process is unsettled.
func (s *Store) BeginCleanupConnection(ctx context.Context, controlID string, revision int64, bindingID string) (InspectionAttempt, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InspectionAttempt{}, err
	}
	defer tx.Rollback()
	if err := requireOpenRevisionTx(ctx, tx, controlID, revision); err != nil {
		return InspectionAttempt{}, err
	}
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND r.kind='native_session' AND l.required_action IN ('archive','delete') AND l.disposition='pending'`,
		controlID, revision).Scan(&pending); err != nil {
		return InspectionAttempt{}, err
	}
	if pending == 0 {
		return InspectionAttempt{}, ErrPhase
	}
	if err := requirePrerequisitesProvedTx(ctx, tx, controlID, revision); err != nil {
		return InspectionAttempt{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	attempt := InspectionAttempt{ID: cleanupID("ins_"), BindingID: bindingID, State: "attempted"}
	if _, err := tx.ExecContext(ctx, `INSERT INTO inspection_attempts(attempt_id,purpose,control_id,control_revision,binding_id,target_json,state,started_at)
 VALUES(?,'disposition',?,?,?,'{}','attempted',?)`, attempt.ID, controlID, revision, nullableText(bindingID), now); err != nil {
		return InspectionAttempt{}, err
	}
	resourceID, err := ensureResourceTx(ctx, tx, ResourceInspection, attempt.ID)
	if err != nil {
		return InspectionAttempt{}, err
	}
	if err := linkResourceTx(ctx, tx, controlID, revision, resourceID, ActionSettle); err != nil {
		return InspectionAttempt{}, err
	}
	return attempt, tx.Commit()
}

// DispositionLink is one pending archive or delete link of a revision.
type DispositionLink struct {
	ResourceID, Action, AdapterID, StoreScope, Locator string
	Effects, Observations                              int
	LastEnded                                          time.Time
}

// PendingDispositions lists a revision's pending archive and delete links,
// with how many effect and observation attempts each has had.
func (s *Store) PendingDispositions(ctx context.Context, controlID string, revision int64) ([]DispositionLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT l.resource_id,l.required_action,r.identity,
 (SELECT count(*) FROM cleanup_attempts a WHERE a.resource_id=l.resource_id AND a.action=l.required_action AND a.mode='effect'),
 (SELECT count(*) FROM cleanup_attempts a WHERE a.resource_id=l.resource_id AND a.action=l.required_action AND a.mode='observation'),
 COALESCE((SELECT MAX(COALESCE(a.ended_at,a.started_at)) FROM cleanup_attempts a WHERE a.resource_id=l.resource_id AND a.action=l.required_action),'')
 FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND r.kind='native_session' AND l.required_action IN ('archive','delete') AND l.disposition='pending'`, controlID, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []DispositionLink
	for rows.Next() {
		var link DispositionLink
		var identity, ended string
		if err := rows.Scan(&link.ResourceID, &link.Action, &identity, &link.Effects, &link.Observations, &ended); err != nil {
			return nil, err
		}
		parts := strings.SplitN(identity, "|", 3)
		if len(parts) != 3 {
			return nil, errInvalidCleanup
		}
		link.AdapterID, link.StoreScope, link.Locator = parts[0], parts[1], parts[2]
		if ended != "" {
			if link.LastEnded, err = time.Parse(time.RFC3339Nano, ended); err != nil {
				return nil, err
			}
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

// ConversationDisposition reports what a removal revision requested for
// its conversation and how its link stands: the action linked (retain,
// archive or delete; empty when no exact conversation was linked) and that
// link's disposition.
func (s *Store) ConversationDisposition(ctx context.Context, controlID string, revision int64) (requested, action, disposition string, err error) {
	var options, upgrade string
	if err = s.db.QueryRowContext(ctx, `SELECT c.options_json,COALESCE(r.upgrade_request,'') FROM binding_controls c
 JOIN obligation_results r ON r.control_id=c.control_id AND r.revision=? WHERE c.control_id=?`, revision, controlID).Scan(&options, &upgrade); err != nil {
		return "", "", "", err
	}
	requested = RequestedConversation(json.RawMessage(options))
	if upgrade != "" {
		requested, _, _ = strings.Cut(upgrade, "@")
	}
	err = s.db.QueryRowContext(ctx, `SELECT l.required_action,l.disposition FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND r.kind='native_session'`, controlID, revision).Scan(&action, &disposition)
	if errors.Is(err, sql.ErrNoRows) {
		return requested, "", "", nil
	}
	return requested, action, disposition, err
}

// reevaluateRevisionFencesTx re-evaluates the adoptability of every native
// conversation a finishing revision linked: a released conversation whose
// fence was held only by this revision becomes adoptable. A D9 fence is
// never cleared (reevaluateFenceTx refuses it).
func reevaluateRevisionFencesTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.resource_id,r.identity FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND r.kind='native_session'`, controlID, revision)
	if err != nil {
		return err
	}
	type linked struct{ resource, identity string }
	var resources []linked
	for rows.Next() {
		var item linked
		if err := rows.Scan(&item.resource, &item.identity); err != nil {
			rows.Close()
			return err
		}
		resources = append(resources, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, item := range resources {
		parts := strings.SplitN(item.identity, "|", 3)
		if len(parts) != 3 {
			continue
		}
		if err := reevaluateFenceTx(ctx, tx, item.resource, parts[0], parts[1], parts[2]); err != nil {
			return err
		}
	}
	return nil
}

// BeginDispositionEffect admits a new archive or delete effect in one
// transaction with its checks: the exact revision is open, its link to the
// conversation is pending, and the ownership claim is still this revision's.
// A D9 close, a newer owner or a final revision refuses before any call.
// The effect reservation of BeginAttempt applies as well.
func (s *Store) BeginDispositionEffect(ctx context.Context, controlID string, revision int64, resourceID, action string) (CleanupAttempt, error) {
	if action != ActionArchive && action != ActionDelete {
		return CleanupAttempt{}, errInvalidCleanup
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CleanupAttempt{}, err
	}
	defer tx.Rollback()
	if err := requireOpenRevisionTx(ctx, tx, controlID, revision); err != nil {
		return CleanupAttempt{}, err
	}
	var identity, disposition string
	if err := tx.QueryRowContext(ctx, `SELECT r.identity,l.disposition FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND l.resource_id=? AND l.required_action=?`, controlID, revision, resourceID, action).Scan(&identity, &disposition); errors.Is(err, sql.ErrNoRows) {
		return CleanupAttempt{}, ErrNotFound
	} else if err != nil {
		return CleanupAttempt{}, err
	}
	if disposition != "pending" {
		return CleanupAttempt{}, ErrPhase
	}
	if err := requirePrerequisitesProvedTx(ctx, tx, controlID, revision); err != nil {
		return CleanupAttempt{}, err
	}
	var claimed int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM native_ownerships WHERE adapter_id||'|'||store_scope||'|'||locator=?
 AND claim_control_id=? AND claim_revision=? AND state IN ('archiving','deleting')`, identity, controlID, revision).Scan(&claimed); err != nil {
		return CleanupAttempt{}, err
	}
	if claimed != 1 {
		return CleanupAttempt{}, ErrResourceFenced
	}
	seq, err := nextCleanupSeq(ctx, tx)
	if err != nil {
		return CleanupAttempt{}, err
	}
	attempt := CleanupAttempt{ID: cleanupID("att_"), ResourceID: resourceID, Action: action, Mode: "effect", State: "in_flight", StartedSeq: seq}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cleanup_attempts(attempt_id,resource_id,action,mode,state,started_seq,started_at) VALUES(?,?,?,'effect','in_flight',?,?)`,
		attempt.ID, resourceID, action, seq, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		if isUnique(err) {
			return CleanupAttempt{}, ErrEffectReserved
		}
		return CleanupAttempt{}, err
	}
	return attempt, tx.Commit()
}

// releaseRemovedOwnershipTx releases a removed binding's conversation that
// it still owns when its removal finishes without a keep link (a no-effect
// disposition restored it, or no retain was linked), then re-evaluates the
// fence through the usual guard.
func releaseRemovedOwnershipTx(ctx context.Context, tx *sql.Tx, b Binding, controlID string, revision int64, now string) error {
	scope := snapshotStore(b.ProfileSnapshot)
	if scope == "" || b.NativeLocator == "" {
		return nil
	}
	o, found, err := getOwnershipTx(ctx, tx, b.AdapterID, scope, b.NativeLocator)
	if err != nil || !found || o.State != OwnershipOwned || o.BindingID != b.ID {
		return err
	}
	// Same rule as a keep: no release while the old worker is unproved.
	if err := requirePrerequisitesProvedTx(ctx, tx, controlID, revision); errors.Is(err, ErrWorkerNotProvedStopped) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE native_ownerships SET state='released',revision=revision+1,updated_at=? WHERE adapter_id=? AND store_scope=? AND locator=? AND revision=?`,
		now, o.AdapterID, o.StoreScope, o.Locator, o.Revision); err != nil {
		return err
	}
	o.Revision++
	if err := recordOwnershipHistoryTx(ctx, tx, o, OwnershipOwned, OwnershipReleased, controlID, revision, now); err != nil {
		return err
	}
	var resourceID string
	err = tx.QueryRowContext(ctx, `SELECT resource_id FROM cleanup_resources WHERE kind='native_session' AND identity=?`,
		NativeSessionIdentity(o.AdapterID, o.StoreScope, o.Locator)).Scan(&resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return reevaluateFenceTx(ctx, tx, resourceID, o.AdapterID, o.StoreScope, o.Locator)
}

// RecordLateNativeHandle keeps a conversation a cut-off spawn returned: no
// ownership claim, but its exact scope and locator become a fenced
// native-session resource with durable late evidence, so it is never
// adopted. Its disposition is left to an explicit later decision.
func (s *Store) RecordLateNativeHandle(ctx context.Context, commandID, locator string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil || !found {
		return err
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	scope := snapshotStore(b.ProfileSnapshot)
	if scope == "" || !validText(locator, 4096) {
		return nil // no exact store: nothing can be keyed or adopted by it
	}
	identity := NativeSessionIdentity(b.AdapterID, scope, locator)
	resourceID, err := ensureResourceTx(ctx, tx, ResourceNativeSession, identity)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE cleanup_resources SET fence=1,updated_at=? WHERE resource_id=?`, now, resourceID); err != nil {
		return err
	}
	evidence, _ := json.Marshal(map[string]string{"command_id": commandID, "locator": locator, "store": scope})
	if _, err := tx.ExecContext(ctx, `INSERT INTO late_evidence(evidence_id,resource_id,kind,evidence_json,action,received_at)
 SELECT ?,?,?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM late_evidence WHERE resource_id=? AND action='retain')`,
		cleanupID("evd_"), resourceID, ResourceNativeSession, string(evidence), ActionRetain, now, resourceID); err != nil {
		return err
	}
	// Every still-open obligation covering the command accounts for the
	// conversation. With no ownership established, it can only be kept: a
	// requested archive or delete is refused by name at the result (the
	// link is retain). Final revisions are never rewritten.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT l.control_id,l.revision FROM obligation_links l
 JOIN cleanup_resources r ON r.resource_id=l.resource_id
 JOIN obligation_results o ON o.control_id=l.control_id AND o.revision=l.revision
 WHERE r.kind='captured_creator' AND r.identity=? AND o.outcome IS NULL`, commandID)
	if err != nil {
		return err
	}
	type covering struct {
		control  string
		revision int64
	}
	var open []covering
	for rows.Next() {
		var item covering
		if err := rows.Scan(&item.control, &item.revision); err != nil {
			rows.Close()
			return err
		}
		open = append(open, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, item := range open {
		if err := linkResourceTx(ctx, tx, item.control, item.revision, resourceID, ActionRetain); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// retainLateHandlesTx satisfies a finishing revision's retain links on
// late native handles (conversations a cut-off command returned, never
// claimed): kept as they are, by doing nothing. Their fence stays: with no
// ownership row, nothing ever clears it.
func retainLateHandlesTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64, now string) error {
	rows, err := tx.QueryContext(ctx, `SELECT l.resource_id FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? AND r.kind='native_session' AND l.required_action='retain' AND l.disposition='pending'
 AND EXISTS (SELECT 1 FROM late_evidence e WHERE e.resource_id=r.resource_id)
 AND NOT EXISTS (SELECT 1 FROM native_ownerships o WHERE o.adapter_id||'|'||o.store_scope||'|'||o.locator=r.identity)`, controlID, revision)
	if err != nil {
		return err
	}
	var resources []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		resources = append(resources, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range resources {
		seq, err := nextCleanupSeq(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO resource_proofs(proof_id,resource_id,action,observed_seq,evidence_json,observed_at) VALUES(?,?,'retain',?,?,?)`,
			cleanupID("prf_"), id, seq, `{"retained":"late native handle, fenced"}`, now); err != nil {
			return err
		}
		if err := satisfyLinksTx(ctx, tx, id, ActionRetain); err != nil {
			return err
		}
	}
	return nil
}

// requirePrerequisitesProvedTx refuses while any worker prerequisite of a
// revision (controller, process, creators) is not proved: a D9-closed
// prerequisite is not evidence that the old worker stopped. The revision's
// own cleanup connections and their processes are not prerequisites.
func requirePrerequisitesProvedTx(ctx context.Context, tx *sql.Tx, controlID string, revision int64) error {
	var unproved int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=?1 AND l.revision=?2 AND l.disposition NOT IN ('satisfied','transferred')
 AND r.kind IN ('controller','process','captured_creator','launch_attempt','reservation')
 AND NOT (r.kind='process' AND EXISTS (SELECT 1 FROM inspection_attempts i WHERE i.purpose='disposition' AND i.control_id=?1 AND i.process_evidence=r.identity))`,
		controlID, revision).Scan(&unproved); err != nil {
		return err
	}
	if unproved != 0 {
		return ErrWorkerNotProvedStopped
	}
	return nil
}

// releaseUnlaunchedOwnershipTx releases the claim a binding holds on its own
// conversation when its enrollment failed before any effect on it. Another
// binding's claim, or a claim already released, is left untouched.
func releaseUnlaunchedOwnershipTx(ctx context.Context, tx *sql.Tx, b Binding, locator string) error {
	scope := snapshotStore(b.ProfileSnapshot)
	if scope == "" || locator == "" {
		return nil
	}
	o, found, err := getOwnershipTx(ctx, tx, b.AdapterID, scope, locator)
	if err != nil || !found || o.State != OwnershipOwned || o.BindingID != b.ID {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE native_ownerships SET state='released',revision=revision+1,updated_at=? WHERE adapter_id=? AND store_scope=? AND locator=? AND revision=?`,
		now, o.AdapterID, o.StoreScope, o.Locator, o.Revision); err != nil {
		return err
	}
	o.Revision++
	return recordOwnershipHistoryTx(ctx, tx, o, OwnershipOwned, OwnershipReleased, "", 0, now)
}

// linkDispositionRequestTx journals an archive or delete request that has no
// exact scope or locator to act on. The request is final at once: not
// performed, with the named reason, and it holds no ownership row and no fence.
func linkDispositionRequestTx(ctx context.Context, tx *sql.Tx, b Binding, controlID string, revision int64, conversation string, supported func(string, string) bool, now string) error {
	action := ActionArchive
	if conversation == ConversationDelete {
		action = ActionDelete
	}
	reason := dispositionRefusal(b, conversation, supported)
	if reason == "" {
		reason = ErrStoreScopeUnknown.Error()
		if snapshotStore(b.ProfileSnapshot) != "" {
			reason = "native_locator_unknown"
		}
	}
	resourceID := cleanupID("res_")
	if _, err := tx.ExecContext(ctx, `INSERT INTO cleanup_resources(resource_id,kind,identity,fence,pending_reason,updated_at) VALUES(?,?,?,0,?,?)`,
		resourceID, ResourceDispositionRequest, fmt.Sprintf("%s|%d|%s", controlID, revision, action), reason, now); err != nil {
		return err
	}
	seq, err := nextCleanupSeq(ctx, tx)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO obligation_links(control_id,revision,resource_id,required_action,disposition,created_seq,updated_at) VALUES(?,?,?,?,'not_performed',?,?)`,
		controlID, revision, resourceID, action, seq, now)
	return err
}

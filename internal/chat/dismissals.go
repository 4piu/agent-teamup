package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

// ErrConfirmationRequired refuses a new dismissal that was not confirmed.
var ErrConfirmationRequired = errors.New("dismissal requires confirmation")

// Dismissal result codes.
const (
	DismissalDismissed        = "dismissed"
	DismissalAlreadyDismissed = "already_dismissed"
	DismissalOptionNotApplied = "option_not_applied"
)

// Cleanup states reported for a dismissal.
const (
	CleanupNone        = "none"
	CleanupNotRecorded = "not_recorded"
)

type DismissRequest struct {
	MemberID            string
	ExpectedRevision    int64
	Confirm             bool
	DeleteNativeSession bool
	IdempotencyKey      string
}

// DismissalOutcome is what one dismiss or leave request did. Response is the
// immutable snapshot recorded with the request; a replay returns it with only
// Replayed changed.
type DismissalOutcome struct {
	Result      string
	DismissalID string
	Member      Member
	Cleanup     string
	CommandID   *string
	Replayed    bool
	Response    json.RawMessage
}

// DismissalRecord is a member's one dismissal and the cleanup it owes.
type DismissalRecord struct {
	DismissalID         string
	MemberID            string
	Kind                string
	CommandID           *string
	CreatedAt           time.Time
	DeleteNativeSession *bool
	EpochBefore         *int64
	EpochAfter          *int64
	Cleanup             string
}

type dismissalResponse struct {
	Result      string  `json:"result"`
	DismissalID string  `json:"dismissal_id"`
	Member      Member  `json:"member"`
	CommandID   *string `json:"command_id"`
}

// DismissMember finally dismisses an agent member. The scoped request key is
// resolved before any revision or confirmation check, so an exact retry
// returns the recorded response even though the first dismissal changed the
// member's revision.
func (r *Repository) DismissMember(ctx context.Context, actor Actor, request DismissRequest) (DismissalOutcome, error) {
	if !joinKeyPattern.MatchString(request.IdempotencyKey) {
		return DismissalOutcome{}, fmt.Errorf("%w: idempotency key is invalid", ErrInvalidRequest)
	}
	if request.ExpectedRevision < 1 {
		return DismissalOutcome{}, fmt.Errorf("%w: expected_revision must be at least 1", ErrInvalidRequest)
	}
	// A dismissal may insert remove controls, which are durable holds.
	releaseHold, holdErr := r.reserveHold(ctx)
	if holdErr != nil {
		return DismissalOutcome{}, holdErr
	}
	defer releaseHold()
	var dismissed string
	defer r.memberDismissed(&dismissed)
	r.mu.Lock()
	defer r.mu.Unlock()
	var outcome DismissalOutcome
	var revoked []string
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		scope := actorScope(actor)
		fingerprint, err := controlFingerprint(scope, request.MemberID, "dismiss", request.DeleteNativeSession, request.ExpectedRevision)
		if err != nil {
			return err
		}
		if replayed, found, err := replayControlRequestTx(ctx, tx, scope, "dismiss", request.IdempotencyKey, fingerprint); err != nil || found {
			outcome = replayed
			return err
		}
		member, err := getMemberTx(ctx, tx, request.MemberID, "")
		if err != nil {
			return err
		}
		if member.Kind != MemberAgent {
			return ErrForbidden
		}
		if member.Membership == MemberDismissed {
			return workerError(409, "member_removed", "The worker was removed.")
		}
		if !request.Confirm {
			return ErrConfirmationRequired
		}
		if member.Revision != request.ExpectedRevision {
			return ErrStaleRevision
		}
		var controlMode string
		if err := tx.QueryRowContext(ctx, `SELECT control_mode FROM agent_members WHERE member_id=?`, member.ID).Scan(&controlMode); err != nil {
			return err
		}
		if controlMode == "managed" {
			_, cutoffs, admitErr := r.createWorkerCommandTx(ctx, tx, actor, member.ID, WorkerCommandRequest{
				Kind: "remove", Args: json.RawMessage(`{"conversation":"keep"}`), IdempotencyKey: request.IdempotencyKey,
			})
			if admitErr != nil {
				return admitErr
			}
			if len(cutoffs) != 1 {
				return fmt.Errorf("%w: remove did not dismiss its member", ErrInvariant)
			}
			outcome, revoked = cutoffs[0].outcome, cutoffs[0].revoked
		} else {
			revision := request.ExpectedRevision
			outcome, revoked, err = r.cutoffTx(ctx, tx, actor, member, "dismiss", scope, &revision, request.DeleteNativeSession)
			if request.DeleteNativeSession {
				outcome.Result = DismissalOptionNotApplied
			}
		}
		if err != nil {
			return err
		}
		if err := r.projectMemberLocked(ctx, tx, &outcome.Member); err != nil {
			return err
		}
		return recordControlRequestTx(ctx, tx, scope, "dismiss", request.IdempotencyKey, fingerprint, request.MemberID,
			request.DeleteNativeSession, &outcome, r.now().UnixMicro())
	})
	if err != nil {
		return DismissalOutcome{}, err
	}
	r.afterCutoffLocked(ctx, outcome, revoked, endedByDismissal)
	dismissed = outcome.Member.ID
	return outcome, nil
}

// LeaveRoom is an agent's own final dismissal. The prepared response is
// returned on this request only: the session is revoked in the same commit.
func (r *Repository) LeaveRoom(ctx context.Context, actor Actor, idempotencyKey string) (DismissalOutcome, error) {
	if !joinKeyPattern.MatchString(idempotencyKey) {
		return DismissalOutcome{}, fmt.Errorf("%w: idempotency key is invalid", ErrInvalidRequest)
	}
	if actor.Role != session.RoleAgent {
		return DismissalOutcome{}, ErrForbidden
	}
	releaseHold, holdErr := r.reserveHold(ctx)
	if holdErr != nil {
		return DismissalOutcome{}, holdErr
	}
	defer releaseHold()
	var dismissed string
	defer r.memberDismissed(&dismissed)
	r.mu.Lock()
	defer r.mu.Unlock()
	var outcome DismissalOutcome
	var revoked []string
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		member, err := r.authorizeMessageSender(ctx, tx, actor)
		if err != nil {
			return err
		}
		scope := actorScope(actor)
		fingerprint, err := controlFingerprint(scope, member.ID, "leave", false, 0)
		if err != nil {
			return err
		}
		if replayed, found, err := replayControlRequestTx(ctx, tx, scope, "leave", idempotencyKey, fingerprint); err != nil || found {
			outcome = replayed
			return err
		}
		outcome, revoked, err = r.cutoffTx(ctx, tx, actor, member, "leave", scope, nil, false)
		if err != nil {
			return err
		}
		if err := r.projectMemberLocked(ctx, tx, &outcome.Member); err != nil {
			return err
		}
		return recordControlRequestTx(ctx, tx, scope, "leave", idempotencyKey, fingerprint, member.ID, false, &outcome, r.now().UnixMicro())
	})
	if err != nil {
		return DismissalOutcome{}, err
	}
	r.afterCutoffLocked(ctx, outcome, revoked, endedByLeaving)
	dismissed = outcome.Member.ID
	return outcome, nil
}

func actorScope(actor Actor) string {
	if actor.Role == session.RoleOperator {
		return "operator"
	}
	return "member:" + actor.MemberID
}

func controlFingerprint(scope, memberID, kind string, deleteNative bool, expectedRevision int64) ([]byte, error) {
	encoded, err := json.Marshal([]any{scope, memberID, kind, deleteNative, expectedRevision})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(encoded)
	return sum[:], nil
}

func replayControlRequestTx(ctx context.Context, tx *sql.Tx, scope, kind, key string, fingerprint []byte) (DismissalOutcome, bool, error) {
	var stored []byte
	var response string
	err := tx.QueryRowContext(ctx, `SELECT request_fingerprint, response_json FROM member_control_requests
WHERE actor_scope = ? AND kind = ? AND idempotency_key = ?`, scope, kind, key).Scan(&stored, &response)
	if errors.Is(err, sql.ErrNoRows) {
		return DismissalOutcome{}, false, nil
	}
	if err != nil {
		return DismissalOutcome{}, false, fmt.Errorf("read control request: %w", err)
	}
	if string(stored) != string(fingerprint) {
		return DismissalOutcome{}, false, ErrIdempotencyConflict
	}
	var snapshot struct {
		Result      string  `json:"result"`
		DismissalID string  `json:"dismissal_id"`
		CommandID   *string `json:"command_id"`
	}
	if err := json.Unmarshal([]byte(response), &snapshot); err != nil {
		return DismissalOutcome{}, false, fmt.Errorf("%w: control response snapshot: %v", ErrInvariant, err)
	}
	return DismissalOutcome{
		Result: snapshot.Result, DismissalID: snapshot.DismissalID, CommandID: snapshot.CommandID,
		Replayed: true, Response: json.RawMessage(response),
	}, true, nil
}

func recordControlRequestTx(ctx context.Context, tx *sql.Tx, scope, kind, key string, fingerprint []byte,
	memberID string, deleteNative bool, outcome *DismissalOutcome, now int64) error {
	response, err := json.Marshal(dismissalResponse{
		Result: outcome.Result, DismissalID: outcome.DismissalID, Member: outcome.Member,
		CommandID: outcome.CommandID,
	})
	if err != nil {
		return err
	}
	options, err := json.Marshal(map[string]bool{"delete_native_session": deleteNative})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO member_control_requests(
actor_scope, kind, idempotency_key, request_fingerprint, target_member_id, requested_options_json,
result_code, dismissal_id, response_json, created_at_us
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, scope, kind, key, fingerprint, memberID, string(options),
		outcome.Result, outcome.DismissalID, string(response), now); err != nil {
		return fmt.Errorf("record control request: %w", err)
	}
	outcome.Response = response
	return nil
}

// cutoffTx revokes the member and its access in one transaction.
// It returns the revoked session IDs for after-commit cleanup.
func (r *Repository) cutoffTx(ctx context.Context, tx *sql.Tx, actor Actor, member Member, kind, scope string,
	revisionConfirmed *int64, deleteNative bool, commandIDs ...string) (DismissalOutcome, []string, error) {
	now := r.now().UnixMicro()
	var commandID any
	if len(commandIDs) > 0 && commandIDs[0] != "" {
		commandID = commandIDs[0]
	}
	dismissalID, err := r.generateID("dsm")
	if err != nil {
		return DismissalOutcome{}, nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO member_dismissals(
dismissal_id, member_id, kind, actor_scope, revision_confirmed, delete_native_session,
epoch_before, epoch_after, created_at_us, command_id
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		dismissalID, member.ID, kind, scope, revisionConfirmed, deleteNative,
		member.AuthorityEpoch, member.AuthorityEpoch+1, now, commandID); err != nil {
		return DismissalOutcome{}, nil, fmt.Errorf("record dismissal: %w", err)
	}
	if err := r.faultAfterCutoffStep("record"); err != nil {
		return DismissalOutcome{}, nil, err
	}
	updated, err := tx.ExecContext(ctx, `UPDATE members SET
status = 'dismissed', revision = revision + 1, authority_epoch = authority_epoch + 1,
updated_at_us = max(?, updated_at_us),
dismissed_at_us = max(?, created_at_us),
last_online_at_us = CASE WHEN ? = '' THEN last_online_at_us
  ELSE max(?, created_at_us, coalesce(last_online_at_us, 0)) END
WHERE member_id = ? AND status = 'active' AND authority_epoch = ?`,
		now, now, r.sessions.CurrentAgent(member.ID), now, member.ID, member.AuthorityEpoch)
	if err != nil {
		return DismissalOutcome{}, nil, fmt.Errorf("dismiss member: %w", err)
	}
	if err := requireOneRow(updated); err != nil {
		return DismissalOutcome{}, nil, err
	}
	if err := r.faultAfterCutoffStep("member"); err != nil {
		return DismissalOutcome{}, nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_members SET
byoc_enrollment_revision = byoc_enrollment_revision + 1,
retired_at_us = (SELECT dismissed_at_us FROM members WHERE members.member_id = agent_members.member_id)
WHERE member_id = ?`, member.ID); err != nil {
		return DismissalOutcome{}, nil, fmt.Errorf("retire dismissed member: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM client_records WHERE member_id = ?", member.ID); err != nil {
		return DismissalOutcome{}, nil, fmt.Errorf("delete dismissed client record: %w", err)
	}
	if err := r.faultAfterCutoffStep("retire"); err != nil {
		return DismissalOutcome{}, nil, err
	}
	var revoked []string
	for _, snapshot := range r.sessions.ForMember(member.ID) {
		revoked = append(revoked, snapshot.ID)
	}
	if err := r.faultAfterCutoffStep("sessions"); err != nil {
		return DismissalOutcome{}, nil, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM channel_cohort_members WHERE member_id = ?", member.ID); err != nil {
		return DismissalOutcome{}, nil, fmt.Errorf("remove dismissed member cohorts: %w", err)
	}
	if err := r.faultAfterCutoffStep("cohorts"); err != nil {
		return DismissalOutcome{}, nil, err
	}
	if err := r.faultAfterCutoffStep("deliveries"); err != nil {
		return DismissalOutcome{}, nil, err
	}
	// A final departure closes questions on either side. A deleting channel
	// owns its remaining batches and events until its purge completes.
	rows, err := tx.QueryContext(ctx, `SELECT q.message_id, m.channel_id
FROM question_batches q JOIN messages m ON m.message_id = q.message_id
WHERE q.state = 'open' AND (m.sender_member_id = ? OR q.answerer_member_id = ?)
AND NOT EXISTS (SELECT 1 FROM channel_deletions cd WHERE cd.channel_id = m.channel_id)
ORDER BY q.created_sequence`, member.ID, member.ID)
	if err != nil {
		return DismissalOutcome{}, nil, fmt.Errorf("read cutoff questions: %w", err)
	}
	var questionIDs []string
	for rows.Next() {
		var messageID, channelID string
		if err := rows.Scan(&messageID, &channelID); err != nil {
			rows.Close()
			return DismissalOutcome{}, nil, fmt.Errorf("scan cutoff question: %w", err)
		}
		if _, deleting := r.deletingChannels[channelID]; !deleting {
			questionIDs = append(questionIDs, messageID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return DismissalOutcome{}, nil, fmt.Errorf("read cutoff questions: %w", err)
	}
	if err := rows.Close(); err != nil {
		return DismissalOutcome{}, nil, fmt.Errorf("close cutoff questions: %w", err)
	}
	for _, messageID := range questionIDs {
		sequence, err := r.appendEventSequence(ctx, tx, actor, "message.question_batch.updated", "message", messageID, nil)
		if err != nil {
			return DismissalOutcome{}, nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE question_batches SET state = 'withdrawn',
closed_sequence = ?, closed_by_member_id = ?, closed_at_us = ? WHERE message_id = ? AND state = 'open'`,
			sequence, member.ID, now, messageID); err != nil {
			return DismissalOutcome{}, nil, fmt.Errorf("withdraw cutoff question: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE message_receipts SET open_reply_by_us = NULL WHERE message_id = ?`, messageID); err != nil {
			return DismissalOutcome{}, nil, fmt.Errorf("close cutoff question deadlines: %w", err)
		}
	}
	dismissed, err := getMemberTx(ctx, tx, member.ID, "")
	if err != nil {
		return DismissalOutcome{}, nil, err
	}
	if err := r.appendEvent(ctx, tx, actor, "member.dismissed", "member", member.ID, &dismissed.Revision); err != nil {
		return DismissalOutcome{}, nil, err
	}
	if err := r.appendActivity(ctx, tx, actor, "member."+kind, "member", member.ID); err != nil {
		return DismissalOutcome{}, nil, err
	}
	if err := r.faultAfterCutoffStep("event"); err != nil {
		return DismissalOutcome{}, nil, err
	}
	var recordedCommand *string
	if len(commandIDs) > 0 && commandIDs[0] != "" {
		value := commandIDs[0]
		recordedCommand = &value
	}
	return DismissalOutcome{Result: DismissalDismissed, DismissalID: dismissalID, Member: dismissed, Cleanup: CleanupNone, CommandID: recordedCommand}, revoked, nil
}

// CutoffSteps names the cutoff's steps in order, for fault injection.
var cutoffSteps = []string{"record", "member", "retire", "sessions", "cohorts", "deliveries", "event"}

func (r *Repository) faultAfterCutoffStep(step string) error {
	if r.cutoffFault == nil {
		return nil
	}
	return r.cutoffFault(step)
}

func (r *Repository) afterCutoffLocked(ctx context.Context, outcome DismissalOutcome, revoked []string, how string) {
	for _, sessionID := range revoked {
		ended, _ := r.sessions.RevokeID(sessionID)
		r.agentSessions.ended(ended, how)
		r.live.cancelSession(sessionID)
	}
	if outcome.Member.ID != "" {
		r.applyOnlineAfterCommitLocked(ctx, &outcome.Member)
	}
}

// GetDismissal returns a member's dismissal record with the controls it owes.
func (r *Repository) GetDismissal(ctx context.Context, memberID string) (DismissalRecord, error) {
	tx, err := r.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return DismissalRecord{}, fmt.Errorf("begin dismissal read: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck -- read-only transaction.
	if _, err := getMemberTx(ctx, tx, memberID, ""); err != nil {
		return DismissalRecord{}, err
	}
	return loadDismissalTx(ctx, tx, memberID)
}

// ErrNotDismissed reports a member that exists but has no dismissal.
var ErrNotDismissed = fmt.Errorf("%w: member is not dismissed", ErrNotFound)

func loadDismissalTx(ctx context.Context, tx *sql.Tx, memberID string) (DismissalRecord, error) {
	var record DismissalRecord
	var createdAt int64
	var deleteNative, epochBefore, epochAfter sql.NullInt64
	var commandID sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT dismissal_id, kind, created_at_us, delete_native_session, epoch_before, epoch_after,
command_id FROM member_dismissals WHERE member_id = ?`, memberID).Scan(
		&record.DismissalID, &record.Kind, &createdAt, &deleteNative, &epochBefore, &epochAfter,
		&commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return DismissalRecord{}, ErrNotDismissed
	}
	if err != nil {
		return DismissalRecord{}, fmt.Errorf("read dismissal: %w", err)
	}
	if commandID.Valid {
		record.CommandID = &commandID.String
	}
	record.MemberID = memberID
	record.CreatedAt = fromUnixMicro(createdAt)
	if deleteNative.Valid {
		value := deleteNative.Int64 == 1
		record.DeleteNativeSession = &value
	}
	if epochBefore.Valid {
		record.EpochBefore, record.EpochAfter = &epochBefore.Int64, &epochAfter.Int64
	}
	if record.Kind == "legacy" {
		record.Cleanup = CleanupNotRecorded
	} else {
		record.Cleanup = CleanupNone
	}

	return record, nil
}

// memberDismissed runs the OnMemberDismissed hook for the ID a committed
// dismissal left behind. It is deferred before the repository lock is taken, so
// it runs after the lock is released and the hook may call the repository.
func (r *Repository) memberDismissed(id *string) {
	if *id != "" && r.onMemberDismissed != nil {
		r.onMemberDismissed(*id)
	}
}

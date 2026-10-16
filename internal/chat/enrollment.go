package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// JoinOutcome reports enrollment state at the join's check point. It is
// current state, so a replayed key never re-applies an earlier join.
type JoinOutcome string

const (
	JoinEnrolled     JoinOutcome = "enrolled"
	JoinManagedOwned JoinOutcome = "managed_owned"
	// JoinDismissed is reported on a replay whose bound member is dismissed.
	JoinDismissed JoinOutcome = "dismissed"
	// JoinRefusedDismissed refuses a new key for a subject whose only rows
	// are retired while the room disallows rejoin. It is kept for the key.
	JoinRefusedDismissed JoinOutcome = "refused_dismissed"
)

type JoinRequest struct {
	Subject        AgentSubject
	DisplayName    string
	Description    string
	AdapterID      string
	AdapterVersion string
	IdempotencyKey string
}

type JoinResult struct {
	RoomInstructions   *RoomInstructions
	Outcome            JoinOutcome
	Member             Member
	EnrollmentRevision int64
	Replayed           bool
}

var joinKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

// EnrollAgent records an explicit BYOC join. It issues no session. A known
// key (scoped by subject) is only a replay and reports current state; an
// unseen key resolves the subject's live row only. A dismissed member is never
// revived: when only retired rows remain, the room setting decides between a
// refusal kept for the key and a new member that inherits nothing. Managed
// members are refused, and that refusal is retained for the key.
func (r *Repository) EnrollAgent(ctx context.Context, request JoinRequest) (JoinResult, error) {
	if err := validateAgentInput(request.Subject, request.DisplayName); err != nil {
		return JoinResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if strings.TrimSpace(request.AdapterID) == "" || strings.TrimSpace(request.AdapterVersion) == "" {
		return JoinResult{}, fmt.Errorf("%w: adapter ID and version are required", ErrInvalidRequest)
	}
	if !joinKeyPattern.MatchString(request.IdempotencyKey) {
		return JoinResult{}, fmt.Errorf("%w: idempotency key is invalid", ErrInvalidRequest)
	}
	fingerprint, err := joinFingerprint(request)
	if err != nil {
		return JoinResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result JoinResult
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		resolve := func() error {
			var storedFingerprint []byte
			var outcome string
			var memberID sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT payload_fingerprint, outcome, member_id FROM agent_join_intents
WHERE connector_namespace = ? AND connector_subject_value = ? AND idempotency_key = ?`,
				request.Subject.Namespace, request.Subject.Value, request.IdempotencyKey).Scan(&storedFingerprint, &outcome, &memberID)
			switch {
			case err == nil:
				if string(storedFingerprint) != string(fingerprint[:]) {
					return ErrIdempotencyConflict
				}
				result.Replayed = true
				if outcome == "refused_dismissed" {
					result.Outcome = JoinRefusedDismissed
					return nil
				}
				if outcome == "refused_managed" {
					result.Outcome = JoinManagedOwned
					if memberID.Valid {
						return r.fillJoinMemberTx(ctx, tx, memberID.String, &result)
					}
					return nil
				}
				if err := r.fillJoinMemberTx(ctx, tx, memberID.String, &result); err != nil {
					return err
				}
				result.Outcome, err = currentJoinOutcomeTx(ctx, tx, result.Member)
				return err
			case !errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("read join intent: %w", err)
			}
			now := r.now().UnixMicro()
			existing, err := findLiveAgentBySubjectTx(ctx, tx, request.Subject)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
			if errors.Is(err, ErrNotFound) {
				retired, err := subjectHasRetiredRowsTx(ctx, tx, request.Subject)
				if err != nil {
					return err
				}
				if retired {
					allowed, err := allowDismissedRejoinTx(ctx, tx)
					if err != nil {
						return err
					}
					if !allowed {
						result.Outcome = JoinRefusedDismissed
						return insertJoinIntentTx(ctx, tx, request, fingerprint[:], "refused_dismissed", "", 0, now)
					}
				}
			}
			if err == nil {
				if managed, err := isManagedTx(ctx, tx, existing.ID); err != nil {
					return err
				} else if managed {
					result.Outcome = JoinManagedOwned
					if err := r.fillJoinMemberTx(ctx, tx, existing.ID, &result); err != nil {
						return err
					}
					return insertJoinIntentTx(ctx, tx, request, fingerprint[:], "refused_managed", existing.ID, result.EnrollmentRevision, now)
				}
			}
			// Only retired rows remain only if the room allows rejoin (checked above).
			member, _, err := r.findOrCreateAgentTx(ctx, tx, request.Subject, request.DisplayName, request.Description, true)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE agent_members SET
byoc_enrolled_at_us = coalesce(byoc_enrolled_at_us, ?),
byoc_enrollment_revision = byoc_enrollment_revision + 1
WHERE member_id = ?`, now, member.ID); err != nil {
				return fmt.Errorf("enroll agent: %w", err)
			}
			if err := r.fillJoinMemberTx(ctx, tx, member.ID, &result); err != nil {
				return err
			}
			result.Outcome = JoinEnrolled
			// Opt-in is a durable membership-policy change: one event per newly
			// applied intent (never on replay or refusal). The resource revision is
			// the member's; the enrollment counter stays in the private payload.
			if err := r.appendEvent(ctx, tx, Actor{}, "member.enrolled", "member", member.ID, &result.Member.Revision,
				map[string]int64{"enrollment_revision": result.EnrollmentRevision}); err != nil {
				return err
			}
			return insertJoinIntentTx(ctx, tx, request, fingerprint[:], "applied", member.ID, result.EnrollmentRevision, now)
		}
		if err := resolve(); err != nil {
			return err
		}
		if result.Outcome == JoinEnrolled {
			policy, err := readRoomInstructions(ctx, tx, r.store.ProjectID())
			if err != nil {
				return err
			}
			result.RoomInstructions = &policy
		}
		return nil
	})
	if err != nil {
		return JoinResult{}, err
	}
	if result.Member.ID != "" {
		r.applyOnlineAfterCommitLocked(ctx, &result.Member)
	}
	return result, nil
}

// ReattachAgentSession is the only BYOC session path. It never creates or
// restores a member. A reconnect with a pin resolves exactly that member and
// epoch; only a genuinely new connector (no pin) looks the subject's live row up.
func (r *Repository) ReattachAgentSession(ctx context.Context, request AgentSessionRequest) (AgentAttachment, error) {
	if request.ManagedOwner != nil {
		return AgentAttachment{}, fmt.Errorf("%w: managed sessions use IssueAgentSession", ErrInvariant)
	}
	return r.issueAgentSession(ctx, request, func(tx *sql.Tx) (Member, error) {
		if request.PinnedMember != nil {
			return resolvePinnedMemberTx(ctx, tx, request.Subject, *request.PinnedMember)
		}
		member, err := findLiveAgentBySubjectTx(ctx, tx, request.Subject)
		if errors.Is(err, ErrNotFound) {
			if retired, retiredErr := subjectHasRetiredRowsTx(ctx, tx, request.Subject); retiredErr != nil {
				return Member{}, retiredErr
			} else if retired {
				return Member{}, ErrMemberDismissed
			}
			return Member{}, ErrNotEnrolled
		}
		if err != nil {
			return Member{}, err
		}
		if member.Membership == MemberDismissed {
			return Member{}, ErrMemberDismissed
		}
		if managed, err := isManagedTx(ctx, tx, member.ID); err != nil {
			return Member{}, err
		} else if managed {
			return Member{}, ErrManagedOwned
		}
		var enrolledAt sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT byoc_enrolled_at_us FROM agent_members WHERE member_id = ?", member.ID).Scan(&enrolledAt); err != nil {
			return Member{}, fmt.Errorf("read enrollment: %w", err)
		}
		if !enrolledAt.Valid {
			return Member{}, ErrNotEnrolled
		}
		return member, nil
	})
}

// resolvePinnedMemberTx validates a reconnect's pinned incarnation before any
// lease is issued. A dismissed member, or one whose epoch has advanced, is
// refused even if a live replacement now exists for the same subject.
func resolvePinnedMemberTx(ctx context.Context, tx *sql.Tx, subject AgentSubject, pin PinnedMember) (Member, error) {
	member, err := getMemberTx(ctx, tx, pin.MemberID, "")
	if errors.Is(err, ErrNotFound) {
		return Member{}, ErrMemberDismissed
	}
	if err != nil {
		return Member{}, err
	}
	if member.Kind != MemberAgent || member.ConnectorNamespace != subject.Namespace || member.ConnectorSubjectValue != subject.Value {
		return Member{}, fmt.Errorf("%w: the pinned member does not belong to this conversation", ErrInvalidRequest)
	}
	if member.Membership != MemberActive || member.AuthorityEpoch != pin.AuthorityEpoch {
		return Member{}, ErrMemberDismissed
	}
	if managed, err := isManagedTx(ctx, tx, member.ID); err != nil {
		return Member{}, err
	} else if managed {
		return Member{}, ErrManagedOwned
	}
	var enrolledAt sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT byoc_enrolled_at_us FROM agent_members WHERE member_id = ?", member.ID).Scan(&enrolledAt); err != nil {
		return Member{}, fmt.Errorf("read enrollment: %w", err)
	}
	if !enrolledAt.Valid {
		return Member{}, ErrNotEnrolled
	}
	return member, nil
}

func joinFingerprint(request JoinRequest) ([sha256.Size]byte, error) {
	encoded, err := json.Marshal([]string{request.DisplayName, request.Description, request.AdapterID, request.AdapterVersion})
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

func isManagedTx(ctx context.Context, tx *sql.Tx, memberID string) (bool, error) {
	owner, err := loadManagedControlTx(ctx, tx, memberID)
	if err != nil {
		return false, err
	}
	return owner != nil && owner.ControlMode == "managed", nil
}

func currentJoinOutcomeTx(ctx context.Context, tx *sql.Tx, member Member) (JoinOutcome, error) {
	if member.Membership == MemberDismissed {
		return JoinDismissed, nil
	}
	managed, err := isManagedTx(ctx, tx, member.ID)
	if err != nil {
		return "", err
	}
	if managed {
		return JoinManagedOwned, nil
	}
	return JoinEnrolled, nil
}

func (r *Repository) fillJoinMemberTx(ctx context.Context, tx *sql.Tx, memberID string, result *JoinResult) error {
	member, err := getMemberTx(ctx, tx, memberID, "")
	if err != nil {
		return err
	}
	result.Member = member
	return tx.QueryRowContext(ctx, "SELECT byoc_enrollment_revision FROM agent_members WHERE member_id = ?", memberID).Scan(&result.EnrollmentRevision)
}

func insertJoinIntentTx(ctx context.Context, tx *sql.Tx, request JoinRequest, fingerprint []byte, outcome, memberID string, revision, now int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO agent_join_intents(
connector_namespace, connector_subject_value, idempotency_key, payload_fingerprint,
outcome, member_id, enrollment_revision, created_at_us
) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, request.Subject.Namespace, request.Subject.Value, request.IdempotencyKey,
		fingerprint, outcome, nullableText(memberID), revision, now)
	if err != nil {
		return fmt.Errorf("record join intent: %w", err)
	}
	return nil
}

package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func (r *Repository) DetachCurrentSession(
	ctx context.Context,
	actor Actor,
	memberID string,
	expectedRevision int64,
) (Member, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result Member
	var detachedSessionID string
	var resolvedDeliveryIDs []string
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		var current sql.NullString
		var revision int64
		err := tx.QueryRowContext(ctx, `SELECT a.current_session_id, m.revision
FROM agent_members a JOIN members m ON m.member_id = a.member_id
WHERE a.member_id = ?`, memberID).Scan(&current, &revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read current session: %w", err)
		}
		if revision != expectedRevision {
			return ErrStaleRevision
		}
		if !current.Valid {
			result, err = getMemberTx(ctx, tx, memberID, "")
			return err
		}
		detachedSessionID = current.String
		now := r.now().UnixMicro()
		if _, err := tx.ExecContext(ctx, "UPDATE agent_members SET current_session_id = NULL WHERE member_id = ? AND current_session_id = ?",
			memberID, detachedSessionID); err != nil {
			return fmt.Errorf("detach agent session: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE members SET
revision = revision + 1,
updated_at_us = max(?, updated_at_us),
last_online_at_us = max(?, created_at_us, coalesce(last_online_at_us, 0))
WHERE member_id = ? AND revision = ?`, now, now, memberID, expectedRevision); err != nil {
			return fmt.Errorf("advance detached member revision: %w", err)
		}
		if err := terminalizeDurableSessionByID(ctx, tx, detachedSessionID, now, "session_detached"); err != nil {
			return err
		}
		resolvedDeliveryIDs, err = r.resolveExecutingDeliveriesBySession(
			ctx, tx, detachedSessionID, now, "session_detached", actor,
		)
		if err != nil {
			return err
		}
		result, err = getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, actor, "member.session.detached", "member", memberID, &result.Revision,
			nil); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "member.session.detach", "member", memberID)
	})
	if err != nil {
		return Member{}, err
	}
	r.deleteExecutionContracts(resolvedDeliveryIDs)
	if detachedSessionID != "" {
		_, _ = r.sessions.RevokeID(detachedSessionID)
		r.live.cancelSession(detachedSessionID)
	}
	r.applyOnlineAfterCommitLocked(ctx, &result)
	return result, nil
}

func (r *Repository) DismissMember(ctx context.Context, actor Actor, memberID string) (DismissResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result DismissResult
	var resolvedExecutionIDs []string
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		member, err := getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		if member.Kind != MemberAgent {
			return ErrForbidden
		}
		if member.Status == MemberDismissed {
			result.Member = member
			return nil
		}
		now := r.now().UnixMicro()
		result.RevokedSessionID = member.CurrentSessionID
		if _, err := tx.ExecContext(ctx, `UPDATE members SET
status = 'dismissed', revision = revision + 1,
updated_at_us = max(?, updated_at_us),
dismissed_at_us = max(?, created_at_us),
last_online_at_us = CASE WHEN ? = '' THEN last_online_at_us
  ELSE max(?, created_at_us, coalesce(last_online_at_us, 0)) END
WHERE member_id = ? AND status = 'active'`, now, now, member.CurrentSessionID, now, memberID); err != nil {
			return fmt.Errorf("dismiss member: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE agent_members SET current_session_id = NULL WHERE member_id = ?", memberID); err != nil {
			return fmt.Errorf("clear dismissed session fence: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM channel_cohort_members
WHERE member_id = ? AND channel_id IN (SELECT channel_id FROM channels WHERE status = 'active')`, memberID); err != nil {
			return fmt.Errorf("remove dismissed member cohorts: %w", err)
		}
		result.CancelledDeliveries, result.UnknownDeliveries, resolvedExecutionIDs, err =
			r.resolveDismissedDeliveries(ctx, tx, memberID, now, actor)
		if err != nil {
			return err
		}
		if result.RevokedSessionID != "" {
			if err := terminalizeDurableSessionByID(ctx, tx, result.RevokedSessionID, now, "member_dismissed"); err != nil {
				return err
			}
		}
		result.Member, err = getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, actor, "member.dismissed", "member", memberID, &result.Member.Revision, nil); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "member.dismiss", "member", memberID)
	})
	if err != nil {
		return DismissResult{}, err
	}
	r.deleteExecutionContracts(resolvedExecutionIDs)
	if result.RevokedSessionID != "" {
		_, _ = r.sessions.RevokeID(result.RevokedSessionID)
		r.live.cancelSession(result.RevokedSessionID)
	}
	r.applyOnlineAfterCommitLocked(ctx, &result.Member)
	return result, nil
}

func (r *Repository) RestoreMember(ctx context.Context, actor Actor, memberID string) (Member, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result Member
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		member, err := getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		if member.Kind != MemberAgent {
			return ErrForbidden
		}
		if member.Status == MemberActive {
			result = member
			return nil
		}
		if err := enforceCountLimit(ctx, tx,
			"SELECT count(*) FROM channel_cohort_members WHERE channel_id = (SELECT channel_id FROM channels WHERE is_global = 1)",
			r.limits.MaxCohortMembers, "global cohort members"); err != nil {
			return err
		}
		now := r.now().UnixMicro()
		if _, err := tx.ExecContext(ctx, `UPDATE members SET
status = 'active', revision = revision + 1, updated_at_us = max(?, updated_at_us), dismissed_at_us = NULL
WHERE member_id = ? AND status = 'dismissed'`, now, memberID); err != nil {
			return fmt.Errorf("restore member: %w", err)
		}
		var globalID string
		if err := tx.QueryRowContext(ctx, "SELECT channel_id FROM channels WHERE is_global = 1").Scan(&globalID); err != nil {
			return fmt.Errorf("find global channel for restoration: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cohort_members(
channel_id, member_id, added_at_us, added_by_member_id
) VALUES(?, ?, ?, ?) ON CONFLICT(channel_id, member_id) DO NOTHING`,
			globalID, memberID, now, nullableActorMember(actor)); err != nil {
			return fmt.Errorf("restore global cohort membership: %w", err)
		}
		result, err = getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, actor, "member.restored", "member", memberID, &result.Revision, nil); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "member.restore", "member", memberID)
	})
	if err == nil {
		r.applyOnlineAfterCommitLocked(ctx, &result)
	}
	return result, err
}

func nullableActorMember(actor Actor) any {
	if actor.MemberID == "" {
		return nil
	}
	return actor.MemberID
}

func terminalizeDurableSessionByID(ctx context.Context, tx *sql.Tx, sessionID string, now int64, reason string) error {
	_, err := tx.ExecContext(ctx, `UPDATE logical_sessions SET
status = CASE WHEN expires_at_us <= ? THEN 'expired' ELSE 'revoked' END,
closed_at_us = max(?, last_renewed_at_us),
close_code = CASE WHEN expires_at_us <= ? THEN 'lease_expired' ELSE ? END
WHERE session_id = ? AND status = 'active'`, now, now, now, reason, sessionID)
	if err != nil {
		return fmt.Errorf("terminalize durable session: %w", err)
	}
	return nil
}

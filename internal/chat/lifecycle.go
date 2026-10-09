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
		_, err = r.resolveExecutingDeliveriesBySession(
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
	if detachedSessionID != "" {
		_, _ = r.sessions.RevokeID(detachedSessionID)
		r.live.cancelSession(detachedSessionID)
	}
	r.applyOnlineAfterCommitLocked(ctx, &result)
	return result, nil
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

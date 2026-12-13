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
		current := r.sessions.CurrentAgent(memberID)
		var revision int64
		err := tx.QueryRowContext(ctx, `SELECT m.revision
FROM agent_members a JOIN members m ON m.member_id = a.member_id
WHERE a.member_id = ?`, memberID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read current session: %w", err)
		}
		if revision != expectedRevision {
			return ErrStaleRevision
		}
		if current == "" {
			result, err = getMemberTx(ctx, tx, memberID, "")
			return err
		}
		detachedSessionID = current
		now := r.now().UnixMicro()
		if _, err := tx.ExecContext(ctx, `UPDATE members SET
revision = revision + 1,
updated_at_us = max(?, updated_at_us),
last_online_at_us = max(?, created_at_us, coalesce(last_online_at_us, 0))
WHERE member_id = ? AND revision = ?`, now, now, memberID, expectedRevision); err != nil {
			return fmt.Errorf("advance detached member revision: %w", err)
		}
		result, err = getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, actor, "member.session.detached", "member", memberID, &result.Revision); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "member.session.detach", "member", memberID)
	})
	if err != nil {
		return Member{}, err
	}
	if detachedSessionID != "" {
		detached, _ := r.sessions.RevokeID(detachedSessionID)
		r.agentSessions.ended(detached, endedByLeaving)
		r.live.cancelSession(detachedSessionID)
	}
	r.applyOnlineAfterCommitLocked(ctx, &result)
	return result, nil
}

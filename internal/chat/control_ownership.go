package chat

import (
	"context"
	"database/sql"
	"errors"
)

// ClaimManagedControl records the manager's verified native-controller claim.
// This is independent from an MCP attachment and is never cleared by expiry.
func (r *Repository) ClaimManagedControl(ctx context.Context, actor ManagedServiceActor, memberID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if actor.Actor.Role != "" {
			return ErrForbidden
		}
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		if err := requireActiveAgentMemberTx(ctx, tx, memberID); err != nil {
			return err
		}
		member, err := getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		var mode, service string
		var generation int64
		err = tx.QueryRowContext(ctx, "SELECT control_mode,coalesce(owner_service_id,''),coalesce(owner_enablement_revision,0) FROM agent_control_owners WHERE member_id=?", memberID).Scan(&mode, &service, &generation)
		if err == nil && mode == "managed" {
			if service == actor.ServiceID && generation == actor.EnablementRevision {
				return nil
			}
			return ErrConflict
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if member.CurrentSessionID != "" {
			return ErrMemberAlreadyOnline
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_control_owners(member_id,control_mode,owner_service_id,owner_enablement_revision) VALUES(?,'managed',?,?) ON CONFLICT(member_id) DO UPDATE SET control_mode='managed',owner_service_id=excluded.owner_service_id,owner_enablement_revision=excluded.owner_enablement_revision`, memberID, actor.ServiceID, actor.EnablementRevision)
		return err
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
	}
	return err
}

// ReleaseManagedControl is called only after verified native-controller exit.
// The current service generation may release its older claim after verified
// exit; a stale service generation cannot release a newer claim.
func (r *Repository) ReleaseManagedControl(ctx context.Context, actor ManagedServiceActor, memberID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if actor.Actor.Role != "" {
			return ErrForbidden
		}
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		var mode, service string
		var generation int64
		err := tx.QueryRowContext(ctx, "SELECT control_mode,coalesce(owner_service_id,''),coalesce(owner_enablement_revision,0) FROM agent_control_owners WHERE member_id=?", memberID).Scan(&mode, &service, &generation)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if service != actor.ServiceID || generation > actor.EnablementRevision {
			return ErrStaleRevision
		}
		if mode == "byoc" {
			return nil
		}
		// Preserve the correlation for exact release replay; it confers no owner.
		_, err = tx.ExecContext(ctx, "UPDATE agent_control_owners SET control_mode='byoc' WHERE member_id=? AND owner_service_id=? AND owner_enablement_revision=?", memberID, actor.ServiceID, generation)
		return err
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
	}
	return err
}

func (r *Repository) authorizeControlAttachmentTx(ctx context.Context, tx *sql.Tx, memberID string, owner *ManagedServiceActor) error {
	var mode, service string
	var generation int64
	err := tx.QueryRowContext(ctx, "SELECT control_mode,coalesce(owner_service_id,''),coalesce(owner_enablement_revision,0) FROM agent_control_owners WHERE member_id=?", memberID).Scan(&mode, &service, &generation)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if owner == nil {
		if mode == "managed" {
			return ErrMemberAlreadyOnline
		}
		return nil
	}
	if owner.Actor.Role != "" {
		return ErrForbidden
	}
	if err := r.authorizeManagedServiceTx(ctx, tx, *owner); err != nil {
		return err
	}
	if mode != "managed" || service != owner.ServiceID || generation != owner.EnablementRevision {
		return ErrSessionFence
	}
	return nil
}

package chat

import (
	"context"
	"fmt"
)

func (hub *liveHub) currentStatus(memberID, sessionID string) *CurrentAgentStatus {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	record := hub.statuses[memberID]
	if record == nil || record.sessionID != sessionID {
		return nil
	}
	status := cloneCurrentAgentStatus(record.current)
	if !hub.clock.Now().UTC().Before(status.FreshUntil) {
		decayAgentStatus(&status)
	}
	return &status
}

func (r *Repository) projectMemberLocked(ctx context.Context, database queryer, member *Member) error {
	member.Status = "offline"
	member.Reason = nil
	member.ObservedAt = nil
	member.DeliveryPaused = false
	if member.Kind == MemberHuman {
		if member.Online {
			member.Status = "online"
		}
		return nil
	}
	member.ControlMode = "byoc"
	if err := database.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM managed_delivery_fences WHERE member_id=? AND state='fenced'),
 coalesce((SELECT control_mode FROM agent_control_owners WHERE member_id=?),'byoc')`, member.ID, member.ID).Scan(&member.DeliveryPaused, &member.ControlMode); err != nil {
		return fmt.Errorf("project member delivery state: %w", err)
	}
	if !member.Online {
		return nil
	}
	member.Status = "unknown"
	if status := r.live.currentStatus(member.ID, member.CurrentSessionID); status != nil {
		member.Status = status.Status
		member.Reason = cloneReason(status.Reason)
		member.ObservedAt = status.ObservedAt
	}
	return nil
}

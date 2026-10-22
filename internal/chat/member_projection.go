package chat

import (
	"context"
	"encoding/json"
	"fmt"
)

func (hub *liveHub) memberRuntimeLocked(member Member) json.RawMessage {
	if member.Kind != MemberAgent || member.Membership != MemberActive {
		return nil
	}
	if record := hub.statuses[member.ID]; record != nil {
		return runtimeDocument(record.runtime, member.Online, member.CurrentSessionID)
	}
	return nil
}

func (hub *liveHub) memberActivity(member Member) *MemberActivity {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return hub.memberActivityLocked(member)
}

func (hub *liveHub) memberActivityLocked(member Member) *MemberActivity {
	if member.Kind != MemberAgent || member.Membership != MemberActive {
		return nil
	}
	record := hub.statuses[member.ID]
	if record == nil {
		if member.Online {
			return &MemberActivity{Status: "unknown"}
		}
		return nil
	}
	status := cloneCurrentAgentStatus(record.current)
	return &MemberActivity{Status: status.Status, Reason: status.Reason, ObservedAt: status.ObservedAt,
		Historical: !member.Online || record.sessionID != member.CurrentSessionID}
}

func (r *Repository) projectMemberLocked(ctx context.Context, database queryer, member *Member) error {
	member.Presence = "offline"
	if member.Online {
		member.Presence = "online"
	}
	r.live.mu.Lock()
	member.Activity = r.live.memberActivityLocked(*member)
	member.Runtime = r.live.memberRuntimeLocked(*member)
	member.ConnectorBuildState = r.live.connectorBuildStateLocked(*member)
	if record := r.live.statuses[member.ID]; record != nil && record.sessionID == member.CurrentSessionID {
		member.ConnectorDiagnostic = record.current.WakeLogDiagnostic
	}
	r.live.mu.Unlock()
	member.DeliveryPaused = false
	if member.Kind == MemberHuman {
		return nil
	}
	member.ControlMode = "byoc"
	if err := database.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM managed_delivery_fences WHERE member_id=? AND state='fenced'),
 coalesce((SELECT control_mode FROM agent_control_owners WHERE member_id=?),'byoc')`, member.ID, member.ID).Scan(&member.DeliveryPaused, &member.ControlMode); err != nil {
		return fmt.Errorf("project member delivery state: %w", err)
	}
	return nil
}

package chat

import (
	"context"
	"encoding/json"
	"fmt"
)

func (hub *liveHub) memberRuntimeLocked(member Member, currentSessionID string) json.RawMessage {
	if member.Kind != MemberAgent || member.Membership != MemberActive {
		return nil
	}
	if record := hub.statuses[member.ID]; record != nil {
		return runtimeDocument(record.runtime, member.Online, currentSessionID)
	}
	return nil
}

func (hub *liveHub) memberActivity(member Member, currentSessionID string) *MemberActivity {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return hub.memberActivityLocked(member, currentSessionID)
}

func (hub *liveHub) memberActivityLocked(member Member, currentSessionID string) *MemberActivity {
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
		Historical: !member.Online || record.sessionID != currentSessionID}
}

func (r *Repository) projectMemberLocked(ctx context.Context, database queryer, member *Member) error {
	online, err := r.onlineMemberIDsLocked(ctx, database)
	if err != nil {
		return err
	}
	member.Online = online[member.ID]
	member.Presence = "offline"
	if member.Online {
		member.Presence = "online"
	}
	currentSessionID := r.sessions.CurrentAgent(member.ID)
	r.live.mu.Lock()
	member.Activity = r.live.memberActivityLocked(*member, currentSessionID)
	member.Runtime = r.live.memberRuntimeLocked(*member, currentSessionID)
	member.ConnectorBuildState = r.live.connectorBuildStateLocked(*member, currentSessionID)
	r.live.mu.Unlock()
	if member.Kind == MemberHuman {
		return nil
	}
	member.ControlMode = "byoc"
	if err := database.QueryRowContext(ctx, `SELECT mail_paused, control_mode FROM agent_members WHERE member_id=?`, member.ID).Scan(&member.MailPaused, &member.ControlMode); err != nil {
		return fmt.Errorf("project member delivery state: %w", err)
	}
	member.Worker, err = projectWorker(ctx, database, member.ID, r.now())
	r.live.mu.Lock()
	r.live.projectWorkerActivityLocked(member)
	r.live.mu.Unlock()
	return err
}

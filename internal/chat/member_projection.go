package chat

import (
	"context"
	"database/sql"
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
	historical := !member.Online || record.sessionID != currentSessionID
	if historical {
		status.LimitHold = nil
	}
	return &MemberActivity{Status: status.Status, Reason: status.Reason, ObservedAt: status.ObservedAt,
		Historical: historical, LimitHold: status.LimitHold}
}

// projectMemberLocked projects one member: who is online and, for an agent,
// its delivery state and worker report.
func (r *Repository) projectMemberLocked(ctx context.Context, database queryer, member *Member) error {
	one := []*Member{member}
	online, err := r.onlineMemberIDsLocked(ctx, database)
	if err != nil {
		return err
	}
	return r.projectMembersWithLocked(ctx, database, one, online)
}

// projectMembersLocked projects a list of members with one online set and one
// statement each for the agents' delivery state and worker reports (AT-468).
func (r *Repository) projectMembersLocked(ctx context.Context, database queryer, members []Member) error {
	if len(members) == 0 {
		return nil
	}
	online, err := r.onlineMemberIDsLocked(ctx, database)
	if err != nil {
		return err
	}
	pointers := make([]*Member, len(members))
	for i := range members {
		pointers[i] = &members[i]
	}
	return r.projectMembersWithLocked(ctx, database, pointers, online)
}

type agentDelivery struct {
	paused  bool
	control string
}

func (r *Repository) projectMembersWithLocked(ctx context.Context, database queryer, members []*Member, online map[string]bool) error {
	var agents []string
	for _, member := range members {
		if member.Kind != MemberHuman {
			agents = append(agents, member.ID)
		}
	}
	delivery, err := readAgentDeliveries(ctx, database, agents)
	if err != nil {
		return err
	}
	workers, err := projectWorkers(ctx, database, agents, r.now())
	if err != nil {
		return err
	}
	for _, member := range members {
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
			continue
		}
		member.ControlMode = "byoc"
		state, found := delivery[member.ID]
		if !found {
			return fmt.Errorf("project member delivery state: %w", sql.ErrNoRows)
		}
		member.MailPaused, member.ControlMode = state.paused, state.control
		member.Worker = workers[member.ID]
		r.live.mu.Lock()
		r.live.projectWorkerActivityLocked(member)
		r.live.mu.Unlock()
	}
	return nil
}

// readAgentDeliveries reads the delivery state of all the given agents in one
// statement.
func readAgentDeliveries(ctx context.Context, database queryer, ids []string) (map[string]agentDelivery, error) {
	result := make(map[string]agentDelivery, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := database.QueryContext(ctx, `SELECT member_id, mail_paused, control_mode FROM agent_members WHERE member_id IN (SELECT value FROM json_each(?))`, string(raw))
	if err != nil {
		return nil, fmt.Errorf("project member delivery state: %w", err)
	}
	for rows.Next() {
		var id string
		var state agentDelivery
		if err := rows.Scan(&id, &state.paused, &state.control); err != nil {
			rows.Close()
			return nil, fmt.Errorf("project member delivery state: %w", err)
		}
		result[id] = state
	}
	if err := closeRows(rows, "member delivery state"); err != nil {
		return nil, err
	}
	return result, nil
}

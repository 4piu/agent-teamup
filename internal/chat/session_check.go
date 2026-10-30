package chat

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/internal/session"
)

// sessionFacts contains authentication and membership facts. Each caller owns
// its refusal order and codes; an operator never uses the agent fences.
type sessionFacts struct {
	Session      session.Session
	Member       *Member
	Current      bool
	EpochCurrent bool
}

func (r *Repository) checkSessionLocked(ctx context.Context, q queryer, actor Actor) (facts sessionFacts, ok bool, err error) {
	if actor.SessionID == "" {
		return facts, false, nil
	}
	if _, pending := r.pendingTerminals[actor.SessionID]; pending {
		return facts, false, nil
	}
	snapshot, active := r.sessions.Active(actor.SessionID, r.now())
	if !active || snapshot.Role != actor.Role || snapshot.ActingMemberID != actor.MemberID {
		return facts, false, nil
	}
	facts.Session = snapshot
	if snapshot.ActingMemberID != "" {
		member, err := scanMemberRow(q.QueryRowContext(ctx, memberSelect+" WHERE m.member_id = ?", snapshot.ActingMemberID))
		if err != nil && !errors.Is(err, ErrNotFound) {
			return facts, false, err
		}
		if err == nil {
			facts.Member = &member
			if snapshot.Role == session.RoleAgent {
				facts.Current = r.sessions.CurrentAgent(member.ID) == snapshot.ID
				facts.EpochCurrent = snapshot.MemberEpoch == member.AuthorityEpoch
			}
		}
	}
	return facts, true, nil
}

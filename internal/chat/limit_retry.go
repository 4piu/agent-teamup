package chat

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/session"
)

var ErrNotHeld = errors.New("member has no open usage-limit hold")

func (r *Repository) RetryMemberLimit(ctx context.Context, credential session.Credential, memberID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return ErrServerStopping
	}
	caller, err := r.lookupSessionLocked(ctx, credential)
	if err != nil {
		return err
	}
	if caller.Role != session.RoleOperator {
		return ErrForbidden
	}
	member, err := getMemberDB(ctx, r.store.DB(), memberID)
	if err != nil {
		return err
	}
	if member.Kind == MemberSystem {
		return ErrNotFound
	}
	return r.live.retryMemberLimit(memberID)
}

func (hub *liveHub) retryMemberLimit(memberID string) error {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	state := hub.members[memberID]
	status := hub.statuses[memberID]
	if !state.active || !state.online || status == nil || status.sessionID != state.sessionID || status.current.LimitHold == nil {
		return ErrNotHeld
	}
	hub.queueLiveEventLocked(LiveEvent{
		Kind: connectorprotocol.MemberLimitRetry,
		LimitRetry: &connectorprotocol.LimitRetryEvent{
			Type: connectorprotocol.MemberLimitRetry, MemberID: memberID,
		},
	}, state.sessionID)
	return nil
}

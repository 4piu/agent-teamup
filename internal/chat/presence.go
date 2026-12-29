package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

// onlineMemberIDsLocked is who has a live session on this server (room.md
// A person or operator with a live session; an agent only with its
// current session and epoch). It reads the acting members of all live
// sessions in one statement, whatever their number.
func (r *Repository) onlineMemberIDsLocked(ctx context.Context, database queryer) (map[string]bool, error) {
	now := r.clock.Now().UTC()
	online := make(map[string]bool)
	var live []session.Session
	var acting []string
	seen := map[string]bool{}
	for _, snapshot := range r.sessions.Snapshots() {
		if snapshot.Status != session.StatusActive || !now.Before(snapshot.ExpiresAt) || snapshot.ServerInstanceID != r.sessions.ServerInstanceID() || snapshot.ActingMemberID == "" {
			continue
		}
		live = append(live, snapshot)
		if !seen[snapshot.ActingMemberID] {
			seen[snapshot.ActingMemberID] = true
			acting = append(acting, snapshot.ActingMemberID)
		}
	}
	if len(live) == 0 {
		return online, nil
	}
	raw, err := json.Marshal(acting)
	if err != nil {
		return nil, err
	}
	rows, err := database.QueryContext(ctx, "SELECT member_id, status, authority_epoch FROM members WHERE member_id IN (SELECT value FROM json_each(?))", string(raw))
	if err != nil {
		return nil, fmt.Errorf("read online member: %w", err)
	}
	type memberState struct {
		status string
		epoch  int64
	}
	states := make(map[string]memberState, len(acting))
	for rows.Next() {
		var id string
		var state memberState
		if err := rows.Scan(&id, &state.status, &state.epoch); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read online member: %w", err)
		}
		states[id] = state
	}
	if err := closeRows(rows, "online members"); err != nil {
		return nil, err
	}
	for _, snapshot := range live {
		state, found := states[snapshot.ActingMemberID]
		if !found {
			return nil, fmt.Errorf("read online member: %w", sql.ErrNoRows)
		}
		if state.status != string(MemberActive) {
			continue
		}
		if snapshot.Role == session.RoleAgent {
			if state.epoch != snapshot.MemberEpoch || r.sessions.CurrentAgent(snapshot.ActingMemberID) != snapshot.ID {
				continue
			}
		} else if snapshot.Role != session.RoleOperator {
			continue
		}
		online[snapshot.ActingMemberID] = true
	}
	return online, nil
}

func (r *Repository) seedLiveMembers(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	members, err := r.listMembersLocked(ctx, r.store.DB())
	if err != nil {
		return err
	}
	r.live.mu.Lock()
	defer r.live.mu.Unlock()
	for _, member := range members {
		r.live.members[member.ID] = liveMemberState{
			online: member.Online, sessionID: r.validAgentSession(member), active: member.Membership == MemberActive,
			member: member,
		}
	}
	return nil
}

func (r *Repository) validAgentSession(member Member) string {
	if member.Kind == MemberAgent && member.Online {
		return r.sessions.CurrentAgent(member.ID)
	}
	return ""
}

func (r *Repository) syncLiveMemberLocked(ctx context.Context, memberID string, publish ...bool) error {
	member, err := getMemberDB(ctx, r.store.DB(), memberID)
	if err != nil {
		return err
	}
	online, err := r.onlineMemberIDsLocked(ctx, r.store.DB())
	if err != nil {
		return err
	}
	member.Online = online[member.ID]
	if err := r.projectMemberLocked(ctx, r.store.DB(), &member); err != nil {
		return err
	}
	r.live.replaceMemberWithPublication(member.ID, member.Online, r.validAgentSession(member), member.Membership == MemberActive, len(publish) > 0 && publish[0], member)
	return nil
}

// syncLiveMemberAfterCommitLocked keeps a committed domain operation truthful:
// a projection read failure cannot turn it into a reported failure or orphan a
// newly issued handle. Failure is represented conservatively as offline until
// the next successful refresh.
func (r *Repository) syncLiveMemberAfterCommitLocked(ctx context.Context, memberID string, activeFallback bool, publish ...bool) {
	if err := r.syncLiveMemberLocked(ctx, memberID, publish...); err != nil {
		r.live.replaceMember(memberID, false, "", activeFallback)
	}
}

func (r *Repository) applyOnlineAfterCommitLocked(ctx context.Context, member *Member) {
	online, err := r.onlineMemberIDsLocked(ctx, r.store.DB())
	if err != nil {
		member.Online = false
	} else {
		member.Online = online[member.ID]
	}
	_ = r.projectMemberLocked(ctx, r.store.DB(), member)
	r.live.replaceMember(member.ID, member.Online, r.validAgentSession(*member), member.Membership == MemberActive, *member)
}

// SetServerBuild names the build connector reports are compared with. It
// defaults to this process's own build; tests and embedders may replace it.
func (r *Repository) SetServerBuild(build buildinfo.Identity) {
	r.live.mu.Lock()
	r.live.serverBuild = build
	r.live.mu.Unlock()
}

func (r *Repository) syncAllLiveMembersLocked(ctx context.Context) error {
	members, err := r.listMembersLocked(ctx, r.store.DB())
	if err != nil {
		return err
	}
	for _, member := range members {
		r.live.replaceMember(member.ID, member.Online, r.validAgentSession(member), member.Membership == MemberActive, member)
	}
	return nil
}

// PeekSessionRole classifies activity without durable reads or session mutation.
func (r *Repository) PeekSessionRole(credential session.Credential) (session.Role, bool) {
	return r.sessions.Peek(credential)
}

// LookupSession authenticates without renewing the lease and validates the
// matching durable row and current agent fence. Discovering expiry is persisted
// before the terminal authentication error is returned.
func (r *Repository) LookupSession(ctx context.Context, credential session.Credential) (session.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lookupSessionLocked(ctx, credential)
}

func (r *Repository) lookupSessionLocked(ctx context.Context, credential session.Credential) (session.Session, error) {
	snapshot, authErr := r.sessions.Lookup(credential)
	if authErr != nil {
		if snapshot.ID != "" && snapshot.Status != session.StatusActive {
			r.agentSessions.ended(snapshot, "")
			r.pendingTerminals[snapshot.ID] = snapshot
			if err := r.flushPendingTerminals(ctx); err != nil {
				r.live.cancelSession(snapshot.ID)
				if snapshot.ActingMemberID != "" {
					r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
				}
				return snapshot, fmt.Errorf("persist terminal session after lookup: %w", err)
			}
			if snapshot.ActingMemberID != "" {
				r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
			}
			r.live.cancelSession(snapshot.ID)
		}
		return snapshot, authErr
	}
	if err := r.validateDurableSessionLocked(ctx, snapshot); err != nil {
		if revoked, revokeErr := r.sessions.RevokeID(snapshot.ID); revokeErr == nil {
			r.agentSessions.ended(revoked, endedByRevokedAccess)
			r.pendingTerminals[revoked.ID] = revoked
			if persistErr := r.flushPendingTerminals(ctx); persistErr != nil {
				r.live.cancelSession(snapshot.ID)
				if snapshot.ActingMemberID != "" {
					r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
				}
				return snapshot, fmt.Errorf("persist fenced session: %w", persistErr)
			}
		}
		r.live.cancelSession(snapshot.ID)
		if snapshot.ActingMemberID != "" {
			r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
		}
		return snapshot, err
	}
	return snapshot, nil
}

func (r *Repository) validateDurableSessionLocked(ctx context.Context, snapshot session.Session) error {
	facts, ok, err := r.checkSessionLocked(ctx, r.store.DB(), ActorFromSession(snapshot))
	if err != nil {
		return err
	}
	if !ok {
		return ErrSessionFence
	}
	if snapshot.Role == session.RoleAgent && (facts.Member == nil || facts.Member.Membership != MemberActive || !facts.Current || !facts.EpochCurrent) {
		return ErrSessionFence
	}
	return nil
}

func (r *Repository) PublishAgentStatus(ctx context.Context, credential session.Credential, request AgentStatusRequest) (CurrentAgentStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return CurrentAgentStatus{}, ErrServerStopping
	}
	snapshot, err := r.lookupSessionLocked(ctx, credential)
	if err != nil {
		return CurrentAgentStatus{}, err
	}
	if snapshot.Role != session.RoleAgent || snapshot.ActingMemberID == "" {
		return CurrentAgentStatus{}, ErrForbidden
	}
	if err := r.syncLiveMemberLocked(ctx, snapshot.ActingMemberID); err != nil {
		return CurrentAgentStatus{}, err
	}
	prepared, err := prepareAgentStatus(snapshot.ActingMemberID, request, r.clock.Now().UTC(), r.live.config)
	if err != nil {
		return CurrentAgentStatus{}, err
	}
	return r.live.publishStatus(snapshot.ActingMemberID, snapshot.ID, prepared)
}

func (r *Repository) RegisterLive(ctx context.Context, credential session.Credential) (LiveRegistration, session.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return LiveRegistration{}, session.Session{}, ErrServerStopping
	}
	snapshot, err := r.lookupSessionLocked(ctx, credential)
	if err != nil {
		return LiveRegistration{}, snapshot, err
	}
	registration, err := r.live.register(snapshot.ID, -1, snapshot.Role == session.RoleOperator)
	if err == nil && snapshot.Role == session.RoleAgent && snapshot.ActingMemberID != "" {
		// Registering the current session's stream is itself a reset
		// sent after the registration is in place.

	}
	return registration, snapshot, err
}

// RegisterLiveCursor atomically records the durable bounds, registers the
// subscriber, and captures the stream's first live snapshot in the same step, so
// no live change falls between the snapshot and the buffer. A missing or
// unresumable cursor also resets the durable position.
func (r *Repository) RegisterLiveCursor(ctx context.Context, credential session.Credential, after int64, present bool) (LiveRegistration, session.Session, LiveSnapshot, int64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return LiveRegistration{}, session.Session{}, LiveSnapshot{}, 0, false, ErrServerStopping
	}
	snapshot, err := r.lookupSessionLocked(ctx, credential)
	if err != nil {
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	defer tx.Rollback() //nolint:errcheck
	watermark, err := storage.ProjectSequenceWatermark(ctx, tx)
	if err != nil {
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	floor, err := storage.ProjectSequenceFloor(ctx, tx)
	if err != nil {
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	reset := !present || after < floor || after > watermark || watermark-after > r.settings.Get().MaxReplayEvents
	position := after
	if reset {
		position = watermark
	}
	registration, err := r.live.register(snapshot.ID, position, snapshot.Role == session.RoleOperator)
	if err != nil {
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	if snapshot.Role == session.RoleAgent && snapshot.ActingMemberID != "" {

	}
	if err := r.syncAllLiveMembersLocked(ctx); err != nil {
		r.live.unregister(registration)
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	live, err := r.live.capture(registration)
	if err != nil {
		r.live.unregister(registration)
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	if err := tx.Commit(); err != nil {
		r.live.unregister(registration)
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	return registration, snapshot, live, watermark, reset, nil
}

// RegisterExternalLive allocates an event subscriber that has no room member
// session and therefore cannot create or renew presence. Transport policy must
// authenticate and fence the supplied stable subscriber identity.
func (r *Repository) RegisterExternalLive(subscriberID string) (LiveRegistration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return LiveRegistration{}, ErrServerStopping
	}
	if subscriberID == "" {
		return LiveRegistration{}, ErrForbidden
	}
	// Position 0 holds pruning until the stream reports where it starts.
	return r.live.register(subscriberID, 0, false)
}

// SetStreamPosition records how far an event stream has sent or read, so
// pruning keeps what the stream has yet to send.
func (r *Repository) SetStreamPosition(registration LiveRegistration, sequence int64) {
	r.live.advance(registration, sequence)
}

func (r *Repository) CaptureLive(ctx context.Context, registration LiveRegistration) (LiveSnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.syncAllLiveMembersLocked(ctx); err != nil {
		return LiveSnapshot{}, err
	}
	return r.live.capture(registration)
}

// ReadLiveSnapshot returns current best-effort process-local projection state
// without allocating a subscriber or consuming any stream limit.
func (r *Repository) ReadLiveSnapshot(ctx context.Context) (LiveSnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.syncAllLiveMembersLocked(ctx); err != nil {
		return LiveSnapshot{}, err
	}
	return r.live.snapshot(), nil
}

func (r *Repository) DrainLive(registration LiveRegistration) ([]LiveEvent, error) {
	return r.live.drain(registration)
}

func (r *Repository) UnregisterLive(registration LiveRegistration) {
	r.live.unregister(registration)
}

func (r *Repository) SetLiveRuntime(state string) error {
	return r.live.setRuntime(LiveRuntime{State: state})
}

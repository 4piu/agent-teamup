package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

func (r *Repository) onlineMemberIDsLocked(ctx context.Context, database queryer) (map[string]bool, error) {
	now := r.clock.Now().UTC()
	memory := make(map[string]session.Session)
	for _, snapshot := range r.sessions.Snapshots() {
		if snapshot.Status == session.StatusActive && now.Before(snapshot.ExpiresAt) &&
			snapshot.ServerInstanceID == r.sessions.ServerInstanceID() {
			memory[snapshot.ID] = snapshot
		}
	}
	rows, err := database.QueryContext(ctx, `SELECT s.session_id, s.role, s.acting_member_id
FROM logical_sessions s
JOIN members m ON m.member_id = s.acting_member_id
LEFT JOIN agent_members a ON a.member_id = m.member_id
WHERE s.server_instance_id = ? AND s.status = 'active' AND s.expires_at_us > ?
  AND m.status = 'active' AND s.acting_member_id IS NOT NULL
  AND ((s.role = 'operator') OR (s.role = 'agent' AND a.current_session_id = s.session_id
       AND s.member_epoch = m.authority_epoch))`,
		r.sessions.ServerInstanceID(), now.UnixMicro())
	if err != nil {
		return nil, fmt.Errorf("read live member sessions: %w", err)
	}
	defer rows.Close()
	online := make(map[string]bool)
	for rows.Next() {
		var sessionID string
		var role session.Role
		var memberID string
		if err := rows.Scan(&sessionID, &role, &memberID); err != nil {
			return nil, fmt.Errorf("scan live member session: %w", err)
		}
		snapshot, ok := memory[sessionID]
		if ok && snapshot.Role == role && snapshot.ActingMemberID == memberID {
			online[memberID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate live member sessions: %w", err)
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
			online: member.Online, sessionID: validAgentSession(member), active: member.Membership == MemberActive,
			member: member,
		}
	}
	return nil
}

func validAgentSession(member Member) string {
	if member.Kind == MemberAgent && member.Online {
		return member.CurrentSessionID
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
	r.live.replaceMemberWithPublication(member.ID, member.Online, validAgentSession(member), member.Membership == MemberActive, len(publish) > 0 && publish[0], member)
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
	r.live.replaceMember(member.ID, member.Online, validAgentSession(*member), member.Membership == MemberActive, *member)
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
		r.live.replaceMember(member.ID, member.Online, validAgentSession(member), member.Membership == MemberActive, member)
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
	var role session.Role
	var memberID sql.NullString
	var status string
	var expiresAt int64
	err := r.store.DB().QueryRowContext(ctx, `SELECT role, acting_member_id, status, expires_at_us
FROM logical_sessions WHERE session_id = ? AND server_instance_id = ?`,
		snapshot.ID, r.sessions.ServerInstanceID()).Scan(&role, &memberID, &status, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSessionFence
	}
	if err != nil {
		return fmt.Errorf("validate durable session: %w", err)
	}
	if role != snapshot.Role || memberID.String != snapshot.ActingMemberID || status != "active" ||
		expiresAt <= r.clock.Now().UTC().UnixMicro() {
		return ErrSessionFence
	}
	if snapshot.Role != session.RoleAgent {
		return nil
	}
	var current sql.NullString
	var memberStatus string
	var epochCurrent bool
	err = r.store.DB().QueryRowContext(ctx, `SELECT a.current_session_id, m.status,
  coalesce(m.authority_epoch = (SELECT member_epoch FROM logical_sessions WHERE session_id = ?), 0)
FROM agent_members a JOIN members m ON m.member_id = a.member_id WHERE a.member_id = ?`,
		snapshot.ID, snapshot.ActingMemberID).Scan(&current, &memberStatus, &epochCurrent)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (memberStatus != string(MemberActive) || current.String != snapshot.ID || !epochCurrent) {
		return ErrSessionFence
	}
	if err != nil {
		return fmt.Errorf("validate durable agent fence: %w", err)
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
	registration, err := r.live.register(snapshot.ID)
	if err == nil && snapshot.Role == session.RoleAgent && snapshot.ActingMemberID != "" {
		// Registering the current session's stream is itself a reset
		// sent after the registration is in place.

	}
	return registration, snapshot, err
}

// RegisterLiveCursor atomically records the durable bounds, registers the
// subscriber, and captures the reset snapshot when the supplied cursor cannot
// be resumed. A missing cursor always resets.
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
	reset := !present || after < floor || after > watermark
	registration, err := r.live.register(snapshot.ID)
	if err != nil {
		return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
	}
	if snapshot.Role == session.RoleAgent && snapshot.ActingMemberID != "" {

	}
	var live LiveSnapshot
	if reset {
		if err := r.syncAllLiveMembersLocked(ctx); err != nil {
			r.live.unregister(registration)
			return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
		}
		live, err = r.live.capture(registration)
		if err != nil {
			r.live.unregister(registration)
			return LiveRegistration{}, snapshot, LiveSnapshot{}, 0, false, err
		}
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
	return r.live.register(subscriberID)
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

func (r *Repository) SetLiveRuntime(state string, idleGraceActive bool) error {
	return r.live.setRuntime(LiveRuntime{State: state, IdleGraceActive: idleGraceActive})
}

package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/session"
)

func (r *Repository) IssueOperatorSession(ctx context.Context, attachHuman bool, humanKeys ...session.HumanKey) (session.Issued, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return session.Issued{}, ErrServerStopping
	}
	var humanID string
	if attachHuman {
		if err := r.store.DB().QueryRowContext(ctx, "SELECT member_id FROM members WHERE kind = 'human'").Scan(&humanID); errors.Is(err, sql.ErrNoRows) {
			return session.Issued{}, fmt.Errorf("%w: project is not bootstrapped", ErrInvariant)
		} else if err != nil {
			return session.Issued{}, fmt.Errorf("find human member: %w", err)
		}
	}
	var key *session.HumanKey
	var prior session.Session
	if len(humanKeys) > 1 {
		return session.Issued{}, ErrInvalidRequest
	}
	if len(humanKeys) == 1 {
		value := humanKeys[0]
		value.Member = humanID
		key = &value
		prior, _ = r.sessions.CurrentHumanSession(value)
	}
	issued, err := r.sessions.Issue(session.IssueRequest{Role: session.RoleOperator, ActingMemberID: humanID, HumanKey: key})
	if err != nil {
		return session.Issued{}, err
	}
	if prior.ID != "" {
		_, _ = r.sessions.ReplaceID(prior.ID)
		r.live.replaceSession(prior.ID)
	}
	if key != nil {
		r.sessions.IndexHumanSession(*key, issued.Session.ID)
		replaces := prior.ConnectionID
		if replaces == "" {
			replaces = "none"
		}
		log.Printf("operator session %s for client %s tab %s replaces %s", issued.Session.ConnectionID, key.Client, key.Tab, replaces)
	}
	if humanID != "" {
		r.syncLiveMemberAfterCommitLocked(ctx, humanID, true)
	}
	return issued, nil
}

// issueAgentSession runs one write transaction: resolve the member, then issue
// and fence its single current session.
func (r *Repository) issueAgentSession(ctx context.Context, request AgentSessionRequest, resolve func(*sql.Tx) (Member, error)) (AgentAttachment, error) {
	if err := validateAgentInput(request.Subject, request.DisplayName); err != nil {
		return AgentAttachment{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if strings.TrimSpace(request.AdapterID) == "" || strings.TrimSpace(request.AdapterVersion) == "" {
		return AgentAttachment{}, fmt.Errorf("%w: adapter ID and version are required", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var attachment AgentAttachment
	var issued session.Issued
	var replacedSessionID string
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		member, err := resolve(tx)
		if err != nil {
			return err
		}
		if member.Membership == MemberDismissed {
			return ErrMemberDismissed
		}
		replacedSessionID = r.sessions.CurrentAgent(member.ID)
		epoch, err := memberEpochForSessionTx(ctx, tx, member.ID)
		if err != nil {
			return err
		}
		issued, err = r.sessions.Issue(session.IssueRequest{Role: session.RoleAgent, ActingMemberID: member.ID, MemberEpoch: epoch})
		if err != nil {
			return err
		}
		attachment.Member, err = getMemberTx(ctx, tx, member.ID, "")
		if err != nil {
			return err
		}
		attachment.ChannelIDs, attachment.Instructions, err = r.onboardingStateTx(ctx, tx, member.ID)
		if err != nil {
			return err
		}
		attachment.RoomInstructions, err = r.readRoomInstructions(ctx, tx, r.store.ProjectID())
		return err
	})
	if err != nil {
		if issued.Handle != "" {
			_, _ = r.sessions.Revoke(issued.Handle)
		}
		return AgentAttachment{}, err
	}
	if !r.sessions.ClaimAgent(attachment.Member.ID, issued.Session.ID, replacedSessionID) {
		_, _ = r.sessions.Revoke(issued.Handle)
		return AgentAttachment{}, ErrMemberAlreadyOnline
	}
	r.agentSessions.issue(issued.Session.ID)
	if replacedSessionID != "" {
		replaced, _ := r.sessions.ReplaceID(replacedSessionID)
		r.agentSessions.ended(replaced, endedByNewer)
		r.live.replaceSession(replacedSessionID)
	}
	r.live.setConnectorBuild(attachment.Member.ID, issued.Session.ID, request.ConnectorBuild)
	r.applyOnlineAfterCommitLocked(ctx, &attachment.Member)
	attachment.Issued = issued
	return attachment, nil
}

// memberEpochForSessionTx reads the epoch an agent session records when it is
// issued for membership authorization.
func memberEpochForSessionTx(ctx context.Context, tx *sql.Tx, memberID string) (int64, error) {
	var epoch int64
	if err := tx.QueryRowContext(ctx, "SELECT authority_epoch FROM members WHERE member_id = ?", memberID).Scan(&epoch); err != nil {
		return 0, fmt.Errorf("read member authority epoch: %w", err)
	}
	return epoch, nil
}

func (r *Repository) Heartbeat(ctx context.Context, credential session.Credential) (session.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return session.Session{}, ErrServerStopping
	}
	snapshot, err := r.sessions.Heartbeat(credential)
	if err != nil {
		if snapshot.ID != "" && snapshot.Status != session.StatusActive {
			r.agentSessions.ended(snapshot, "")
			r.pendingTerminals[snapshot.ID] = snapshot
			if persistErr := r.flushPendingTerminals(ctx); persistErr != nil {
				r.live.cancelSession(snapshot.ID)
				if snapshot.ActingMemberID != "" {
					r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
				}
				return session.Session{}, fmt.Errorf("persist terminal session after failed heartbeat: %w", persistErr)
			}
			if snapshot.ActingMemberID != "" {
				r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
			}
			r.live.cancelSession(snapshot.ID)
		}
		return session.Session{}, err
	}
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		facts, ok, err := r.checkSessionLocked(ctx, tx, ActorFromSession(snapshot))
		if err != nil {
			return err
		}
		if !ok || snapshot.Role == session.RoleAgent && (facts.Member == nil || facts.Member.Membership != MemberActive || !facts.Current || !facts.EpochCurrent) {
			return ErrSessionFence
		}
		return nil
	})
	if err != nil {
		var revoked session.Session
		var revokeErr error
		if revoked, revokeErr = r.sessions.Revoke(credential); revokeErr == nil {
			r.agentSessions.ended(revoked, endedByRevokedAccess)
			r.pendingTerminals[revoked.ID] = revoked
			_ = r.flushPendingTerminals(ctx)
		}
		if revoked.ID != "" {
			r.live.cancelSession(revoked.ID)
			if revoked.ActingMemberID != "" {
				r.syncLiveMemberAfterCommitLocked(ctx, revoked.ActingMemberID, true)
			}
		}
		return session.Session{}, err
	}
	if snapshot.ActingMemberID != "" {
		now := r.clock.Now().UTC()
		if _, err := r.store.DB().ExecContext(ctx, `UPDATE members SET last_online_at_us = ? WHERE member_id = ? AND (last_online_at_us IS NULL OR last_online_at_us < ?)`, now.UnixMicro(), snapshot.ActingMemberID, now.Add(-r.sessions.HeartbeatRecommendation()).UnixMicro()); err != nil {
			log.Printf("teamup: record renewed member last-seen: %v", err)
		}
	}
	if snapshot.ActingMemberID != "" {
		r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
	}
	return snapshot, nil
}

func (r *Repository) CloseSession(ctx context.Context, credential session.Credential) (session.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() {
		return session.Session{}, ErrServerStopping
	}
	snapshot, err := r.sessions.Close(credential)
	if err != nil {
		return session.Session{}, err
	}
	r.agentSessions.ended(snapshot, endedByConnector)
	if err := r.persistTerminalSession(ctx, snapshot); err != nil {
		r.live.cancelSession(snapshot.ID)
		if snapshot.ActingMemberID != "" {
			r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
		}
		return session.Session{}, err
	}
	if snapshot.ActingMemberID != "" {
		r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
	}
	r.live.cancelSession(snapshot.ID)
	return snapshot, nil
}

func (r *Repository) ReapExpiredSessions(ctx context.Context) ([]session.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	expired := r.sessions.ReapExpired()
	defer r.sessions.PurgeEnded()
	for _, snapshot := range expired {
		r.pendingTerminals[snapshot.ID] = snapshot
		r.agentSessions.ended(snapshot, endedByLease)
	}
	persistErr := r.flushPendingTerminals(ctx)
	seenMembers := make(map[string]struct{})
	for _, snapshot := range expired {
		if snapshot.ActingMemberID == "" {
			continue
		}
		if _, seen := seenMembers[snapshot.ActingMemberID]; seen {
			continue
		}
		seenMembers[snapshot.ActingMemberID] = struct{}{}
		r.syncLiveMemberAfterCommitLocked(ctx, snapshot.ActingMemberID, true)
	}
	for _, snapshot := range expired {
		r.live.cancelSession(snapshot.ID)
	}
	if persistErr != nil {
		return expired, persistErr
	}
	return expired, nil
}

// ShutdownSessions ends the process-local sessions and records last-seen.
func (r *Repository) ShutdownSessions(ctx context.Context) error {
	defer r.agentSessions.flush(true) // after the lock is released, before the process can exit
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, snapshot := range r.sessions.Snapshots() {
		if snapshot.Status == session.StatusActive {
			ended, err := r.sessions.RevokeID(snapshot.ID)
			if err != nil {
				return err
			}
			r.agentSessions.ended(ended, endedByShutdown)
			r.pendingTerminals[ended.ID] = ended
		}
	}
	if err := r.flushPendingTerminals(ctx); err != nil {
		return err
	}
	r.live.allOffline()
	r.live.cancelAll()
	return nil
}

func (r *Repository) persistTerminalSession(ctx context.Context, snapshot session.Session) error {
	r.pendingTerminals[snapshot.ID] = snapshot
	if err := r.flushPendingTerminals(ctx); err != nil {
		return err
	}
	return nil
}

func (r *Repository) flushPendingTerminals(ctx context.Context) error {
	if len(r.pendingTerminals) == 0 {
		return nil
	}
	ids := make([]string, 0, len(r.pendingTerminals))
	for id := range r.pendingTerminals {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			snapshot := r.pendingTerminals[id]
			if _, _, err := r.persistTerminalSessionTx(ctx, tx, snapshot); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, id := range ids {
		delete(r.pendingTerminals, id)
	}
	return nil
}

func (r *Repository) persistTerminalSessionTx(
	ctx context.Context,
	tx *sql.Tx,
	snapshot session.Session,
) (int64, bool, error) {
	terminalAt := snapshot.ClosedAt.UnixMicro()
	if snapshot.ActingMemberID == "" {
		return terminalAt, true, nil
	}
	if snapshot.Role == session.RoleAgent {
		if current := r.sessions.CurrentAgent(snapshot.ActingMemberID); current != "" && current != snapshot.ID {
			return terminalAt, false, nil
		}
	} else {
		for _, other := range r.sessions.ForMember(snapshot.ActingMemberID) {
			if other.ID != snapshot.ID && other.Role == session.RoleOperator && r.now().Before(other.ExpiresAt) {
				return terminalAt, false, nil
			}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE members SET last_online_at_us = max(?, created_at_us, coalesce(last_online_at_us, 0)) WHERE member_id = ?`, terminalAt, snapshot.ActingMemberID)
	if err != nil {
		return 0, false, fmt.Errorf("record offline presence: %w", err)
	}
	return terminalAt, true, nil
}

func (r *Repository) onboardingStateTx(ctx context.Context, tx *sql.Tx, memberID string) ([]string, []Instruction, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.channel_id, i.instruction_digest, i.revision,
i.author_role, i.author_member_id, i.updated_at_us
FROM channel_cohort_members cm
JOIN channels c ON c.channel_id = cm.channel_id
LEFT JOIN channel_instructions i ON i.channel_id = c.channel_id
WHERE cm.member_id = ? AND c.status = 'active' AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=c.channel_id)
ORDER BY c.name`, memberID)
	if err != nil {
		return nil, nil, fmt.Errorf("load onboarding state: %w", err)
	}
	defer rows.Close()
	var channelIDs []string
	var instructions []Instruction
	for rows.Next() {
		var channelID string
		var text, role, author sql.NullString
		var revision, updated sql.NullInt64
		if err := rows.Scan(&channelID, &text, &revision, &role, &author, &updated); err != nil {
			return nil, nil, fmt.Errorf("scan onboarding state: %w", err)
		}
		channelIDs = append(channelIDs, channelID)
		if text.Valid {
			instructions = append(instructions, Instruction{
				ChannelID: channelID, Text: r.instructionText(ChannelInstructionFile(channelID)), Revision: revision.Int64,
				AuthorRole: session.Role(role.String), AuthorMemberID: author.String,
				UpdatedAt: fromUnixMicro(updated.Int64),
			})
		}
	}
	return channelIDs, instructions, rows.Err()
}

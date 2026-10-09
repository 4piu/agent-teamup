package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/session"
)

func (r *Repository) IssueOperatorSession(ctx context.Context, attachHuman bool) (session.Issued, error) {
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
	issued, err := r.sessions.Issue(session.IssueRequest{Role: session.RoleOperator, ActingMemberID: humanID})
	if err != nil {
		return session.Issued{}, err
	}
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		return insertLogicalSession(ctx, tx, issued.Session, "", "")
	})
	if err != nil {
		_, _ = r.sessions.Revoke(issued.Handle)
		return session.Issued{}, err
	}
	if humanID != "" {
		r.syncLiveMemberAfterCommitLocked(ctx, humanID, true)
	}
	return issued, nil
}

// IssueAgentSession attaches a managed-owned agent. BYOC connectors use
// ReattachAgentSession (lookup only) after an explicit EnrollAgent.
func (r *Repository) IssueAgentSession(ctx context.Context, request AgentSessionRequest) (AgentAttachment, error) {
	if request.ManagedOwner == nil {
		return AgentAttachment{}, fmt.Errorf("%w: BYOC sessions are issued only by reattach", ErrInvariant)
	}
	return r.issueAgentSession(ctx, request, func(tx *sql.Tx) (Member, error) {
		member, _, err := r.findOrCreateAgentTx(ctx, tx, request.Subject, request.DisplayName, request.Description, false)
		return member, err
	})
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
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		member, err := resolve(tx)
		if err != nil {
			return err
		}
		if member.Membership == MemberDismissed {
			return ErrMemberDismissed
		}
		if member.CurrentSessionID != "" {
			return ErrMemberAlreadyOnline
		}
		if err := r.authorizeControlAttachmentTx(ctx, tx, member.ID, request.ManagedOwner); err != nil {
			return err
		}
		epoch, err := memberEpochForSessionTx(ctx, tx, member.ID)
		if err != nil {
			return err
		}
		issued, err = r.sessions.Issue(session.IssueRequest{Role: session.RoleAgent, ActingMemberID: member.ID, MemberEpoch: epoch})
		if err != nil {
			return err
		}
		if err := insertLogicalSession(ctx, tx, issued.Session, request.AdapterID, request.AdapterVersion); err != nil {
			return err
		}
		updated, err := tx.ExecContext(ctx, `UPDATE agent_members SET current_session_id = ?
WHERE member_id = ? AND current_session_id IS NULL`, issued.Session.ID, member.ID)
		if err != nil {
			return fmt.Errorf("attach current agent session: %w", err)
		}
		count, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrMemberAlreadyOnline
		}
		attachment.Member, err = getMemberTx(ctx, tx, member.ID, "")
		if err != nil {
			return err
		}
		attachment.ChannelIDs, attachment.Instructions, err = onboardingStateTx(ctx, tx, member.ID)
		return err
	})
	if err != nil {
		if issued.Handle.Value() != "" {
			_, _ = r.sessions.Revoke(issued.Handle)
		}
		return AgentAttachment{}, err
	}
	r.applyOnlineAfterCommitLocked(ctx, &attachment.Member)
	attachment.Issued = issued
	return attachment, nil
}

// memberEpochForSessionTx reads the epoch an agent session records when it is
// issued. P0 only records it; P1 adds the authorization checks.
func memberEpochForSessionTx(ctx context.Context, tx *sql.Tx, memberID string) (int64, error) {
	var epoch int64
	if err := tx.QueryRowContext(ctx, "SELECT authority_epoch FROM members WHERE member_id = ?", memberID).Scan(&epoch); err != nil {
		return 0, fmt.Errorf("read member authority epoch: %w", err)
	}
	return epoch, nil
}

func insertLogicalSession(ctx context.Context, tx *sql.Tx, snapshot session.Session, adapterID, adapterVersion string) error {
	var memberID any
	if snapshot.ActingMemberID != "" {
		memberID = snapshot.ActingMemberID
	}
	var memberEpoch any
	if snapshot.MemberEpoch != 0 {
		memberEpoch = snapshot.MemberEpoch
	}
	var adapterIDValue, adapterVersionValue any
	if adapterID != "" {
		adapterIDValue, adapterVersionValue = adapterID, adapterVersion
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO logical_sessions(
session_id, server_instance_id, role, acting_member_id, adapter_id, adapter_version,
status, issued_at_us, last_renewed_at_us, expires_at_us, member_epoch
) VALUES(?, ?, ?, ?, ?, ?, 'active', ?, ?, ?, ?)`,
		snapshot.ID, snapshot.ServerInstanceID, snapshot.Role, memberID,
		adapterIDValue, adapterVersionValue, snapshot.IssuedAt.UnixMicro(),
		snapshot.LastRenewedAt.UnixMicro(), snapshot.ExpiresAt.UnixMicro(), memberEpoch,
	)
	if err != nil {
		return fmt.Errorf("insert logical session: %w", err)
	}
	return nil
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
		query := `UPDATE logical_sessions SET last_renewed_at_us = ?, expires_at_us = ?
WHERE session_id = ? AND server_instance_id = ? AND status = 'active'`
		args := []any{snapshot.LastRenewedAt.UnixMicro(), snapshot.ExpiresAt.UnixMicro(), snapshot.ID, r.sessions.ServerInstanceID()}
		if snapshot.Role == session.RoleAgent {
			query += ` AND EXISTS (
SELECT 1 FROM agent_members a JOIN members m ON m.member_id = a.member_id
WHERE a.member_id = ? AND a.current_session_id = logical_sessions.session_id AND m.status = 'active'
  AND m.authority_epoch = logical_sessions.member_epoch)`
			args = append(args, snapshot.ActingMemberID)
		}
		updated, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("persist session heartbeat: %w", err)
		}
		count, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrSessionFence
		}
		return nil
	})
	if err != nil {
		var revoked session.Session
		var revokeErr error
		if revoked, revokeErr = r.sessions.Revoke(credential); revokeErr == nil {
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
	for _, snapshot := range expired {
		r.pendingTerminals[snapshot.ID] = snapshot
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

func (r *Repository) presenceDemandLocked(ctx context.Context) (bool, error) {
	var present bool
	err := r.store.DB().QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM logical_sessions s
WHERE s.server_instance_id = ? AND s.status = 'active' AND s.expires_at_us > ?
  AND (s.role = 'agent' OR (s.role = 'operator' AND s.acting_member_id IS NOT NULL))
)`, r.sessions.ServerInstanceID(), r.clock.Now().UTC().UnixMicro()).Scan(&present)
	if err != nil {
		return false, fmt.Errorf("read logical-session presence demand: %w", err)
	}
	return present, nil
}

// PresenceDemand reports whether this server instance currently has an
// unexpired attached-human or agent session. Unattached operator sessions do
// not keep an on-demand server alive.
func (r *Repository) PresenceDemand(ctx context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.presenceDemandLocked(ctx)
}

// RefreshPresenceDemand samples durable presence and applies the sample while
// holding the ordinary mutation gate. This prevents two concurrent refreshes
// from publishing database samples in reverse mutation order. apply must not
// call back into Repository.
func (r *Repository) RefreshPresenceDemand(ctx context.Context, apply func(bool)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	present, err := r.presenceDemandLocked(ctx)
	if err != nil {
		return err
	}
	apply(present)
	return nil
}

// BeginIdleDrain closes ordinary mutation admission only when a fresh durable
// presence read and the process-local idle predicate both still authorize it.
// It provides the winning boundary between new attachment/manual-hold demand
// and idle shutdown. eligible must not call back into Repository.
func (r *Repository) BeginIdleDrain(ctx context.Context, eligible func() bool) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() || r.draining {
		return true, nil
	}
	present, err := r.presenceDemandLocked(ctx)
	if err != nil {
		return false, err
	}
	if present || !eligible() {
		return false, nil
	}
	r.drainRequested.Store(true)
	r.draining = true
	r.notifyExecutionChanged()
	return true, nil
}

// ShutdownSessions durably revokes every active logical session owned by this
// server instance. The process-local bearer state disappears with the process;
// this transaction makes durable presence and current-agent fences agree
// before a clean shutdown completes.
func (r *Repository) ShutdownSessions(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		now := r.now().UnixMicro()
		rows, err := tx.QueryContext(ctx, `SELECT session_id, role, acting_member_id
FROM logical_sessions WHERE server_instance_id = ? AND status = 'active'
ORDER BY session_id`,
			r.sessions.ServerInstanceID())
		if err != nil {
			return fmt.Errorf("list shutdown sessions: %w", err)
		}
		type activeSession struct {
			id, role string
			memberID sql.NullString
		}
		var active []activeSession
		for rows.Next() {
			var item activeSession
			if err := rows.Scan(&item.id, &item.role, &item.memberID); err != nil {
				rows.Close()
				return fmt.Errorf("scan shutdown session: %w", err)
			}
			active = append(active, item)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close shutdown session rows: %w", err)
		}
		_, err = r.resolveExecutingDeliveriesQuery(ctx, tx, now, "server_shutdown", Actor{},
			`SELECT d.delivery_id, d.revision FROM deliveries d
JOIN logical_sessions s ON s.session_id = d.executing_session_id
WHERE d.state = 'executing' AND s.status = 'active' AND s.server_instance_id = ?
ORDER BY d.delivery_id`, r.sessions.ServerInstanceID())
		if err != nil {
			return err
		}
		for _, item := range active {
			if item.role == string(session.RoleAgent) && item.memberID.Valid {
				if _, err := tx.ExecContext(ctx, `UPDATE agent_members SET current_session_id = NULL
WHERE member_id = ? AND current_session_id = ?`, item.memberID.String, item.id); err != nil {
					return fmt.Errorf("clear shutdown session fence: %w", err)
				}
			}
			if item.memberID.Valid {
				if _, err := tx.ExecContext(ctx, `UPDATE members SET
last_online_at_us = max(?, created_at_us, coalesce(last_online_at_us, 0))
WHERE member_id = ?`, now, item.memberID.String); err != nil {
					return fmt.Errorf("record shutdown offline presence: %w", err)
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE logical_sessions SET
status = 'revoked', closed_at_us = max(?, last_renewed_at_us), close_code = 'server_shutdown'
WHERE session_id = ? AND status = 'active'`, now, item.id); err != nil {
				return fmt.Errorf("revoke shutdown session: %w", err)
			}
		}
		return nil
	})
	if err != nil {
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
		resolutions := make(map[string]sessionDeliveryResolution, len(ids))
		for _, id := range ids {
			snapshot := r.pendingTerminals[id]
			terminalAt, changed, err := r.persistTerminalSessionTx(ctx, tx, snapshot, terminalCode(snapshot.Status))
			if err != nil {
				return err
			}
			if changed && snapshot.Role == session.RoleAgent {
				resolutions[id] = sessionDeliveryResolution{at: terminalAt, code: terminalCode(snapshot.Status)}
			}
		}
		var err error
		_, err = r.resolveExecutingDeliveriesForSessions(ctx, tx, resolutions, Actor{})
		return err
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
	code string,
) (int64, bool, error) {
	updated, err := tx.ExecContext(ctx, `UPDATE logical_sessions SET
status = ?, closed_at_us = max(?, last_renewed_at_us), close_code = ?
WHERE session_id = ? AND status = 'active'`, snapshot.Status,
		snapshot.ClosedAt.UnixMicro(), code, snapshot.ID)
	if err != nil {
		return 0, false, fmt.Errorf("persist terminal session: %w", err)
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return 0, false, err
	}
	if count == 0 {
		return 0, false, nil
	}
	var terminalAt int64
	if err := tx.QueryRowContext(ctx, "SELECT closed_at_us FROM logical_sessions WHERE session_id = ?", snapshot.ID).Scan(&terminalAt); err != nil {
		return 0, false, fmt.Errorf("read terminal session timestamp: %w", err)
	}
	if snapshot.Role == session.RoleAgent {
		if _, err := tx.ExecContext(ctx, `UPDATE agent_members SET current_session_id = NULL
WHERE member_id = ? AND current_session_id = ?`, snapshot.ActingMemberID, snapshot.ID); err != nil {
			return 0, false, fmt.Errorf("clear terminal session fence: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE members SET
last_online_at_us = max(?, created_at_us, coalesce(last_online_at_us, 0)) WHERE member_id = ?`,
			terminalAt, snapshot.ActingMemberID); err != nil {
			return 0, false, fmt.Errorf("record agent offline presence: %w", err)
		}
	} else if snapshot.ActingMemberID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE members SET
last_online_at_us = max(?, created_at_us, coalesce(last_online_at_us, 0))
WHERE member_id = ? AND NOT EXISTS (
  SELECT 1 FROM logical_sessions s
  WHERE s.role = 'operator' AND s.acting_member_id = ? AND s.status = 'active'
		)`, terminalAt, snapshot.ActingMemberID, snapshot.ActingMemberID); err != nil {
			return 0, false, fmt.Errorf("record human offline presence: %w", err)
		}
	}
	return terminalAt, true, nil
}

func terminalCode(status session.Status) string {
	switch status {
	case session.StatusClosed:
		return "client_closed"
	case session.StatusExpired:
		return "lease_expired"
	case session.StatusRevoked:
		return "session_revoked"
	default:
		return "session_revoked"
	}
}

func onboardingStateTx(ctx context.Context, tx *sql.Tx, memberID string) ([]string, []Instruction, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.channel_id, i.instruction_text, i.revision,
i.author_role, i.author_member_id, i.updated_at_us
FROM channel_cohort_members cm
JOIN channels c ON c.channel_id = cm.channel_id
LEFT JOIN channel_instructions i ON i.channel_id = c.channel_id
WHERE cm.member_id = ? AND c.status = 'active'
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
				ChannelID: channelID, Text: text.String, Revision: revision.Int64,
				AuthorRole: session.Role(role.String), AuthorMemberID: author.String,
				UpdatedAt: fromUnixMicro(updated.Int64),
			})
		}
	}
	return channelIDs, instructions, rows.Err()
}

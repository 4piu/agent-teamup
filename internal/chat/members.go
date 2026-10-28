package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

func (r *Repository) BootstrapProject(ctx context.Context, humanDisplayName, humanDescription string) (BootstrapResult, error) {
	if strings.TrimSpace(humanDisplayName) == "" {
		return BootstrapResult{}, errors.New("human display name is required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result BootstrapResult
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		var humanCount, globalCount int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM members WHERE kind = 'human'").Scan(&humanCount); err != nil {
			return fmt.Errorf("count human members: %w", err)
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM channels WHERE is_global = 1").Scan(&globalCount); err != nil {
			return fmt.Errorf("count global channels: %w", err)
		}
		if humanCount == 1 && globalCount == 1 {
			var err error
			result.Human, err = getMemberTx(ctx, tx, "", MemberHuman)
			if err != nil {
				return err
			}
			result.Global, err = getGlobalChannelTx(ctx, tx)
			return err
		}
		if humanCount != 0 || globalCount != 0 {
			return fmt.Errorf("%w: partial project bootstrap", ErrInvariant)
		}
		now := r.now()
		humanID, err := r.generateID("mem")
		if err != nil {
			return err
		}
		channelID, err := r.generateID("chn")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO members(
member_id, kind, display_name, description, status, created_at_us, updated_at_us
) VALUES(?, 'human', ?, ?, 'active', ?, ?)`,
			humanID, humanDisplayName, nullableText(humanDescription), now.UnixMicro(), now.UnixMicro()); err != nil {
			return fmt.Errorf("create human member: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channels(
channel_id, name, is_global, status, created_at_us, updated_at_us
) VALUES(?, 'global', 1, 'active', ?, ?)`, channelID, now.UnixMicro(), now.UnixMicro()); err != nil {
			return fmt.Errorf("create global channel: %w", err)
		}
		one := int64(1)
		if err := r.appendEvent(ctx, tx, Actor{}, "member.created", "member", humanID, &one, nil); err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, Actor{}, "channel.created", "channel", channelID, &one, nil); err != nil {
			return err
		}
		result.Human, err = getMemberTx(ctx, tx, humanID, "")
		if err != nil {
			return err
		}
		result.Global, err = getChannelTx(ctx, tx, channelID)
		return err
	})
	if err == nil {
		r.applyOnlineAfterCommitLocked(ctx, &result.Human)
	}
	return result, err
}

func (r *Repository) GetMember(ctx context.Context, memberID string) (Member, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	member, err := getMemberDB(ctx, r.store.DB(), memberID)
	if err != nil {
		return Member{}, err
	}
	online, err := r.onlineMemberIDsLocked(ctx, r.store.DB())
	if err != nil {
		return Member{}, err
	}
	member.Online = online[member.ID]
	if err := r.projectMemberLocked(ctx, r.store.DB(), &member); err != nil {
		return Member{}, err
	}
	return member, nil
}

func (r *Repository) ListMembers(ctx context.Context) ([]Member, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.listMembersLocked(ctx, r.store.DB())
}

func (r *Repository) listMembersLocked(ctx context.Context, database queryer) ([]Member, error) {
	rows, err := database.QueryContext(ctx, memberSelect+" WHERE m.status = 'active' ORDER BY m.created_at_us, m.member_id")
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	defer rows.Close()
	var members []Member
	for rows.Next() {
		member, err := scanMember(rows)
		if err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	online, err := r.onlineMemberIDsLocked(ctx, database)
	if err != nil {
		return nil, err
	}
	for index := range members {
		members[index].Online = online[members[index].ID]
		if err := r.projectMemberLocked(ctx, database, &members[index]); err != nil {
			return nil, err
		}
	}
	return members, nil
}

func (r *Repository) FindOrCreateAgent(
	ctx context.Context,
	subject AgentSubject,
	displayName, description string,
) (Member, bool, error) {
	if err := validateAgentInput(subject, displayName); err != nil {
		return Member{}, false, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var member Member
	var created bool
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		var err error
		member, created, err = r.findOrCreateAgentTx(ctx, tx, subject, displayName, description, false)
		return err
	})
	if err == nil {
		r.applyOnlineAfterCommitLocked(ctx, &member)
	}
	return member, created, err
}

// findOrCreateAgentTx resolves the subject's live row or creates a new member.
// A dismissed member is never revived. When the subject has only retired rows,
// a new member is created only if the caller has already decided that a
// replacement is allowed (an explicit join with rejoin enabled); otherwise the
// subject is refused as dismissed.
func (r *Repository) findOrCreateAgentTx(
	ctx context.Context,
	tx *sql.Tx,
	subject AgentSubject,
	displayName, description string,
	allowAfterRetired bool,
) (Member, bool, error) {
	member, err := findLiveAgentBySubjectTx(ctx, tx, subject)
	if err == nil {
		return member, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Member{}, false, err
	}
	if !allowAfterRetired {
		retired, err := subjectHasRetiredRowsTx(ctx, tx, subject)
		if err != nil {
			return Member{}, false, err
		}
		if retired {
			return Member{}, false, ErrMemberDismissed
		}
	}
	now := r.now()
	memberID, err := r.generateID("mem")
	if err != nil {
		return Member{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO members(
member_id, kind, display_name, description, status, created_at_us, updated_at_us
) VALUES(?, 'agent', ?, ?, 'active', ?, ?)`, memberID, displayName,
		nullableText(description), now.UnixMicro(), now.UnixMicro()); err != nil {
		return Member{}, false, fmt.Errorf("create agent member: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_members(
member_id, connector_namespace, connector_subject_value
) VALUES(?, ?, ?)`, memberID, subject.Namespace, subject.Value); err != nil {
		return Member{}, false, fmt.Errorf("create agent subject: %w", err)
	}
	var globalID string
	if err := tx.QueryRowContext(ctx, "SELECT channel_id FROM channels WHERE is_global = 1").Scan(&globalID); errors.Is(err, sql.ErrNoRows) {
		return Member{}, false, fmt.Errorf("%w: project has no global channel", ErrInvariant)
	} else if err != nil {
		return Member{}, false, fmt.Errorf("find global channel: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cohort_members(
channel_id, member_id, added_at_us
) VALUES(?, ?, ?)`, globalID, memberID, now.UnixMicro()); err != nil {
		return Member{}, false, fmt.Errorf("add agent to global cohort: %w", err)
	}
	one := int64(1)
	if err := r.appendEvent(ctx, tx, Actor{}, "member.created", "member", memberID, &one,
		map[string]string{"connector_namespace": subject.Namespace}); err != nil {
		return Member{}, false, err
	}
	member, err = getMemberTx(ctx, tx, memberID, "")
	return member, true, err
}

func (r *Repository) UpdateMemberMetadata(
	ctx context.Context,
	actor Actor,
	memberID string,
	expectedRevision int64,
	displayName, description string,
) (Member, error) {
	return r.UpdateMemberDetails(ctx, actor, memberID, expectedRevision, displayName, description, nil)
}

var avatarSeedPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidAvatarSeed reports whether text may be a member's avatar seed.
func ValidAvatarSeed(text string) bool { return avatarSeedPattern.MatchString(text) }

// UpdateMemberDetails changes a member's display name, description and
// avatar seed in one revision step. A nil avatarSeed leaves it unchanged; an
// empty one clears it, so the member ID is the seed again.
func (r *Repository) UpdateMemberDetails(
	ctx context.Context,
	actor Actor,
	memberID string,
	expectedRevision int64,
	displayName, description string,
	avatarSeed *string,
) (Member, error) {
	if strings.TrimSpace(displayName) == "" {
		return Member{}, fmt.Errorf("%w: member display name is required", ErrInvalidRequest)
	}
	if avatarSeed != nil && *avatarSeed != "" && !ValidAvatarSeed(*avatarSeed) {
		return Member{}, fmt.Errorf("%w: avatar seed must be 1 to 64 letters, digits, - or _", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result Member
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		now := r.now().UnixMicro()
		updated, err := tx.ExecContext(ctx, `UPDATE members SET
display_name = ?, description = ?,
avatar_seed = CASE WHEN ? THEN ? ELSE avatar_seed END,
revision = revision + 1, updated_at_us = max(?, updated_at_us)
WHERE member_id = ? AND revision = ?`, displayName, nullableText(description),
			avatarSeed != nil, nullableText(derefString(avatarSeed)), now, memberID, expectedRevision)
		if err != nil {
			return fmt.Errorf("update member metadata: %w", err)
		}
		count, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return classifyMemberRevision(ctx, tx, memberID)
		}
		result, err = getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, actor, "member.updated", "member", memberID, &result.Revision, nil); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "member.update", "member", memberID)
	})
	if err == nil {
		r.applyOnlineAfterCommitLocked(ctx, &result)
	}
	return result, err
}

func (r *Repository) SetAgentProfile(
	ctx context.Context,
	actor Actor,
	memberID string,
	expectedRevision int64,
	profile AgentProfile,
) (Member, error) {
	if profile != ProfileWorker && profile != ProfileCoordinator {
		return Member{}, fmt.Errorf("%w: invalid agent profile", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result Member
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		now := r.now().UnixMicro()
		updated, err := tx.ExecContext(ctx, `UPDATE members SET
revision = revision + 1, updated_at_us = max(?, updated_at_us)
WHERE member_id = ? AND kind = 'agent' AND revision = ?`, now, memberID, expectedRevision)
		if err != nil {
			return fmt.Errorf("advance member profile revision: %w", err)
		}
		count, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return classifyMemberRevision(ctx, tx, memberID)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE agent_members SET profile = ? WHERE member_id = ?", profile, memberID); err != nil {
			return fmt.Errorf("set agent profile: %w", err)
		}
		result, err = getMemberTx(ctx, tx, memberID, "")
		if err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, actor, "member.profile.updated", "member", memberID, &result.Revision,
			map[string]AgentProfile{"profile": profile}); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "member.profile.update", "member", memberID)
	})
	if err == nil {
		r.applyOnlineAfterCommitLocked(ctx, &result)
	}
	return result, err
}

func validateAgentInput(subject AgentSubject, displayName string) error {
	if strings.TrimSpace(subject.Namespace) == "" || strings.TrimSpace(subject.Value) == "" {
		return errors.New("connector subject namespace and value are required")
	}
	if strings.TrimSpace(displayName) == "" {
		return errors.New("agent display name is required")
	}
	return nil
}

const memberSelect = `SELECT
m.member_id, m.kind, m.display_name, m.description, m.status, m.revision, m.authority_epoch,
m.created_at_us, m.updated_at_us, m.dismissed_at_us, m.last_online_at_us,
m.human_status, m.human_status_automatic, m.human_status_updated_at_us, m.avatar_seed,
a.profile, a.connector_namespace, a.connector_subject_value, a.current_session_id, coalesce(a.mail_paused,0),
CASE
  WHEN m.kind = 'agent' THEN CASE WHEN a.current_session_id IS NULL THEN 0 ELSE 1 END
  ELSE CASE WHEN EXISTS (
    SELECT 1 FROM logical_sessions s
    WHERE s.role = 'operator' AND s.acting_member_id = m.member_id AND s.status = 'active'
  ) THEN 1 ELSE 0 END
END AS online,
w.state, w.incident_id, w.reason, w.opened_at_us, w.updated_at_us, w.opened_by_session_id
FROM members m LEFT JOIN agent_members a ON a.member_id = m.member_id
LEFT JOIN wake_health w ON w.member_id = m.member_id`

type rowScanner interface {
	Scan(...any) error
}

func scanMember(row rowScanner) (Member, error) {
	var member Member
	var description, profile, namespace, subject, currentSession, avatarSeed sql.NullString
	var dismissedAt, lastOnline, statusUpdated sql.NullInt64
	var createdAt, updatedAt int64
	var online int
	var status HumanStatus
	var wakeState, incidentID, wakeReason, wakeSession sql.NullString
	var wakeOpened, wakeUpdated sql.NullInt64
	if err := row.Scan(
		&member.ID, &member.Kind, &member.DisplayName, &description, &member.Membership,
		&member.Revision, &member.AuthorityEpoch, &createdAt, &updatedAt, &dismissedAt, &lastOnline,
		&status.State, &status.Automatic, &statusUpdated, &avatarSeed,
		&profile, &namespace, &subject, &currentSession, &member.MailPaused, &online,
		&wakeState, &incidentID, &wakeReason, &wakeOpened, &wakeUpdated, &wakeSession,
	); err != nil {
		return Member{}, fmt.Errorf("scan member: %w", err)
	}
	member.Description = description.String
	member.AvatarSeed = avatarSeed.String
	member.Profile = AgentProfile(profile.String)
	member.ConnectorNamespace = namespace.String
	member.ConnectorSubjectValue = subject.String
	member.CurrentSessionID = currentSession.String
	member.Online = online == 1
	if wakeState.Valid {
		member.WakeHealth = &WakeHealth{State: wakeState.String, IncidentID: incidentID.String, Reason: wakeReason.String,
			OpenedAt: fromUnixMicro(wakeOpened.Int64), UpdatedAt: fromUnixMicro(wakeUpdated.Int64), OpenedBySessionID: wakeSession.String}
	}
	member.CreatedAt = fromUnixMicro(createdAt)
	member.UpdatedAt = fromUnixMicro(updatedAt)
	member.DismissedAt = nullableTime(dismissedAt)
	member.LastOnlineAt = nullableTime(lastOnline)
	if member.Kind == MemberHuman {
		// Never set: available since the member was created.
		status.UpdatedAt = member.CreatedAt
		if statusUpdated.Valid {
			status.UpdatedAt = fromUnixMicro(statusUpdated.Int64)
		}
		member.HumanStatus = &status
	}
	return member, nil
}

func getMemberDB(ctx context.Context, db *sql.DB, memberID string) (Member, error) {
	return scanMemberRow(db.QueryRowContext(ctx, memberSelect+" WHERE m.member_id = ?", memberID))
}

func getMemberTx(ctx context.Context, tx *sql.Tx, memberID string, kind MemberKind) (Member, error) {
	query := memberSelect
	var args []any
	if memberID != "" {
		query += " WHERE m.member_id = ?"
		args = append(args, memberID)
	} else if kind != "" {
		query += " WHERE m.kind = ?"
		args = append(args, kind)
	} else {
		return Member{}, errors.New("member lookup requires ID or kind")
	}
	return scanMemberRow(tx.QueryRowContext(ctx, query, args...))
}

func scanMemberRow(row *sql.Row) (Member, error) {
	member, err := scanMember(row)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(errors.Unwrap(err), sql.ErrNoRows) {
		return Member{}, ErrNotFound
	}
	return member, err
}

// findLiveAgentBySubjectTx resolves the subject's one non-retired row.
// Retired rows are history and never match.
func findLiveAgentBySubjectTx(ctx context.Context, tx *sql.Tx, subject AgentSubject) (Member, error) {
	query := memberSelect + ` WHERE a.connector_namespace = ? AND a.connector_subject_value = ? AND a.retired_at_us IS NULL`
	return scanMemberRow(tx.QueryRowContext(ctx, query, subject.Namespace, subject.Value))
}

func subjectHasRetiredRowsTx(ctx context.Context, tx *sql.Tx, subject AgentSubject) (bool, error) {
	var retired bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_members
WHERE connector_namespace = ? AND connector_subject_value = ? AND retired_at_us IS NOT NULL)`,
		subject.Namespace, subject.Value).Scan(&retired); err != nil {
		return false, fmt.Errorf("inspect retired subject: %w", err)
	}
	return retired, nil
}

func classifyMemberRevision(ctx context.Context, tx *sql.Tx, memberID string) error {
	var revision int64
	if err := tx.QueryRowContext(ctx, "SELECT revision FROM members WHERE member_id = ?", memberID).Scan(&revision); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("classify member revision: %w", err)
	}
	return ErrStaleRevision
}

func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableTime(value sql.NullInt64) time.Time {
	if !value.Valid {
		return time.Time{}
	}
	return fromUnixMicro(value.Int64)
}

func fromUnixMicro(value int64) time.Time { return time.UnixMicro(value).UTC() }

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

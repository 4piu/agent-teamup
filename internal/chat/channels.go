package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/session"
)

const maxInstructionBytes = 64 << 10

// ChannelCreateResult includes replay status without changing the channel
// representation returned by reads and updates.
type ChannelCreateResult struct {
	Channel
	Replayed bool
}

func (r *Repository) GetChannel(ctx context.Context, viewer EventViewer, channelID string) (Channel, error) {
	return readableChannel(ctx, r.store.DB(), viewer, channelID)
}

func (r *Repository) ListChannels(ctx context.Context, viewer EventViewer) ([]Channel, error) {
	predicate, args := readableChannelSQL("channels", viewer)
	rows, err := r.store.DB().QueryContext(ctx, channelSelect+" WHERE "+predicate+" ORDER BY is_global DESC, name, channel_id", args...)
	if err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}
	defer rows.Close()
	var channels []Channel
	for rows.Next() {
		channel, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		channels = append(channels, channel)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}
	return channels, nil
}

func (r *Repository) CreateChannel(ctx context.Context, actor Actor, key, name, description string) (ChannelCreateResult, error) {
	if err := validateIdempotencyKey(key); err != nil {
		return ChannelCreateResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "global" {
		return ChannelCreateResult{}, fmt.Errorf("%w: non-global channel name is required", ErrInvalidRequest)
	}
	canonical, err := json.Marshal(struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}{Name: name, Description: description})
	if err != nil {
		return ChannelCreateResult{}, fmt.Errorf("encode channel create request: %w", err)
	}
	digest := sha256.Sum256(canonical)
	r.mu.Lock()
	defer r.mu.Unlock()
	var result ChannelCreateResult
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		actorKind, actorScope := "operator", "operator"
		var actorMemberID any
		if actor.MemberID != "" && actor.Role == session.RoleAgent {
			actorKind, actorScope = "member", "member:"+actor.MemberID
			actorMemberID = actor.MemberID
		}
		var storedDigest []byte
		var existingID string
		err := tx.QueryRowContext(ctx, `SELECT request_digest_sha256, result_channel_id
FROM idempotency_records WHERE project_id = ? AND actor_scope = ?
AND operation = 'channel.create' AND idempotency_key = ?`,
			r.store.ProjectID(), actorScope, key).Scan(&storedDigest, &existingID)
		if err == nil {
			if !bytes.Equal(storedDigest, digest[:]) {
				return ErrIdempotencyConflict
			}
			if deleting, err := channelDeleting(ctx, tx, existingID); err != nil {
				return err
			} else if deleting {
				return ErrChannelDeleted
			}
			result.Channel, err = getChannelTx(ctx, tx, existingID)
			result.Replayed = true
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read channel idempotency: %w", err)
		}
		var consumedDigest []byte
		err = tx.QueryRowContext(ctx, `SELECT request_digest_sha256 FROM consumed_channel_create_keys
WHERE project_id = ? AND actor_scope = ? AND idempotency_key = ?`,
			r.store.ProjectID(), actorScope, key).Scan(&consumedDigest)
		if err == nil {
			if !bytes.Equal(consumedDigest, digest[:]) {
				return ErrIdempotencyConflict
			}
			return ErrChannelDeleted
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read consumed channel create key: %w", err)
		}
		channelID, err := r.generateID("chn")
		if err != nil {
			return err
		}
		now := r.now().UnixMicro()
		if _, err := tx.ExecContext(ctx, `INSERT INTO channels(
channel_id, name, description, is_global, status, created_at_us, updated_at_us
) VALUES(?, ?, ?, 0, 'active', ?, ?)`, channelID, name, nullableText(description), now, now); err != nil {
			return fmt.Errorf("create channel: %w", err)
		}
		result.Channel, err = getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_member_id, actor_scope, operation,
idempotency_key, request_digest_sha256, result_channel_id, created_at_us
) VALUES(?, ?, ?, ?, 'channel.create', ?, ?, ?, ?)`,
			r.store.ProjectID(), actorKind, actorMemberID, actorScope,
			key, digest[:], channelID, now); err != nil {
			return fmt.Errorf("record channel idempotency: %w", err)
		}
		if err := r.appendEvent(ctx, tx, actor, "channel.created", "channel", channelID, &result.Revision); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "channel.create", "channel", channelID)
	})
	return result, err
}

// UpdateChannelMetadata replaces mutable channel display metadata under an
// expected revision. Global retains its fixed name but may update description.
func (r *Repository) UpdateChannelMetadata(
	ctx context.Context,
	actor Actor,
	channelID string,
	expectedRevision int64,
	name, description string,
) (Channel, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Channel{}, fmt.Errorf("%w: channel name is required", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result Channel
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := mutableChannel(ctx, tx, channelID); err != nil {
			return err
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		channel, err := getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if channel.Status == "archived" {
			return ErrChannelArchived
		}
		if channel.Revision != expectedRevision {
			return ErrStaleRevision
		}
		if channel.Global && name != "global" {
			return ErrGlobalChannel
		}
		if !channel.Global && name == "global" {
			return ErrGlobalChannel
		}
		now := r.now().UnixMicro()
		updated, err := tx.ExecContext(ctx, `UPDATE channels SET
name = ?, description = ?, revision = revision + 1, updated_at_us = max(?, updated_at_us)
WHERE channel_id = ? AND revision = ? AND status = 'active'`,
			name, nullableText(description), now, channelID, expectedRevision)
		if err != nil {
			return fmt.Errorf("update channel metadata: %w", err)
		}
		count, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrStaleRevision
		}
		result, err = getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, actor, "channel.updated", "channel", channelID, &result.Revision); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "channel.update", "channel", channelID)
	})
	return result, err
}

func (r *Repository) ArchiveChannel(ctx context.Context, actor Actor, channelID string, expectedRevision int64) (Channel, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result Channel
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := mutableChannel(ctx, tx, channelID); err != nil {
			return err
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		channel, err := getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if channel.Global {
			return ErrGlobalChannel
		}
		if channel.Status == "archived" {
			result = channel
			return nil
		}
		if channel.Revision != expectedRevision {
			return ErrStaleRevision
		}
		now := r.now().UnixMicro()
		if _, err := tx.ExecContext(ctx, `UPDATE channels SET
status = 'archived', revision = revision + 1,
updated_at_us = max(?, updated_at_us), archived_at_us = max(?, created_at_us)
WHERE channel_id = ? AND revision = ? AND status = 'active'`, now, now, channelID, expectedRevision); err != nil {
			return fmt.Errorf("archive channel: %w", err)
		}
		result, err = getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if err := r.appendEvent(ctx, tx, actor, "channel.archived", "channel", channelID, &result.Revision); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "channel.archive", "channel", channelID)
	})
	return result, err
}

func (r *Repository) SetChannelCohort(
	ctx context.Context,
	actor Actor,
	channelID string,
	expectedRevision int64,
	memberIDs []string,
) (CohortUpdate, error) {
	memberIDs = uniqueSorted(memberIDs)
	r.mu.Lock()
	defer r.mu.Unlock()
	var result CohortUpdate
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := mutableChannel(ctx, tx, channelID); err != nil {
			return err
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		channel, err := getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if channel.Status == "archived" {
			return ErrChannelArchived
		}
		if channel.Global {
			return ErrGlobalChannel
		}
		if channel.Revision != expectedRevision {
			return ErrStaleRevision
		}
		for _, memberID := range memberIDs {
			var kind, status string
			if err := tx.QueryRowContext(ctx, "SELECT kind, status FROM members WHERE member_id = ?", memberID).Scan(&kind, &status); errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			} else if err != nil {
				return fmt.Errorf("validate cohort member: %w", err)
			} else if kind != string(MemberAgent) {
				return fmt.Errorf("%w: channel cohorts contain agents only", ErrConflict)
			} else if status != string(MemberActive) {
				return ErrMemberDismissed
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM channel_cohort_members WHERE channel_id = ?", channelID); err != nil {
			return fmt.Errorf("replace channel cohort: %w", err)
		}
		now := r.now().UnixMicro()
		var addedBy any
		if actor.MemberID != "" {
			addedBy = actor.MemberID
		}
		for _, memberID := range memberIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cohort_members(
channel_id, member_id, added_at_us, added_by_member_id
) VALUES(?, ?, ?, ?)`, channelID, memberID, now, addedBy); err != nil {
				return fmt.Errorf("add channel cohort member: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE channels SET
revision = revision + 1, updated_at_us = max(?, updated_at_us)
WHERE channel_id = ? AND revision = ?`,
			now, channelID, expectedRevision); err != nil {
			return fmt.Errorf("advance channel cohort revision: %w", err)
		}
		result.Channel, err = getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		result.MemberIDs = append([]string(nil), memberIDs...)
		if err := r.appendEvent(ctx, tx, actor, "channel.cohort.updated", "channel", channelID,
			&result.Channel.Revision); err != nil {
			return err
		}
		return r.appendActivity(ctx, tx, actor, "channel.cohort.update", "channel", channelID)
	})
	return result, err
}

func (r *Repository) GetChannelCohort(ctx context.Context, viewer EventViewer, channelID string) ([]string, error) {
	return r.getChannelCohortSnapshot(ctx, viewer, channelID, nil)
}

func (r *Repository) getChannelCohortSnapshot(ctx context.Context, viewer EventViewer, channelID string, afterChannel func()) ([]string, error) {
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := readableChannel(ctx, tx, viewer, channelID); err != nil {
		return nil, err
	}
	if afterChannel != nil {
		afterChannel()
	}
	rows, err := tx.QueryContext(ctx, `SELECT member_id
FROM channel_cohort_members WHERE channel_id = ? ORDER BY member_id`, channelID)
	if err != nil {
		return nil, fmt.Errorf("list channel cohort: %w", err)
	}
	defer rows.Close()
	var memberIDs []string
	for rows.Next() {
		var memberID string
		if err := rows.Scan(&memberID); err != nil {
			return nil, fmt.Errorf("scan channel cohort: %w", err)
		}
		memberIDs = append(memberIDs, memberID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate channel cohort: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close channel cohort: %w", err)
	}
	return memberIDs, tx.Commit()
}

func (r *Repository) UpdateInstruction(
	ctx context.Context,
	actor Actor,
	channelID string,
	expectedRevision int64,
	text string,
) (Instruction, error) {
	if (text != "" && strings.TrimSpace(text) == "") || !utf8.ValidString(text) || len(text) > maxInstructionBytes {
		return Instruction{}, fmt.Errorf("%w: instruction text is blank, invalid, or too large", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result Instruction
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := mutableChannel(ctx, tx, channelID); err != nil {
			return err
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		channel, err := getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if channel.Status == "archived" {
			return ErrChannelArchived
		}
		var currentRevision int64
		err = tx.QueryRowContext(ctx, "SELECT revision FROM channel_instructions WHERE channel_id = ?", channelID).Scan(&currentRevision)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read channel instruction revision: %w", err)
		}
		if currentRevision != expectedRevision {
			return ErrStaleRevision
		}
		now := r.now().UnixMicro()
		nextRevision := currentRevision + 1
		sequence, err := r.appendEventSequence(ctx, tx, actor, "channel.instructions.updated", "channel", channelID, &nextRevision)
		if err != nil {
			return err
		}
		authorMember := nullableText(actor.MemberID)
		if currentRevision == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO channel_instructions(
channel_id, instruction_digest, revision, author_role, author_member_id, updated_at_us, changed_sequence
) VALUES(?, ?, 1, ?, ?, ?, ?)`, channelID, instructionDigest(text), actor.Role, authorMember, now, sequence)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE channel_instructions SET
instruction_digest = ?, revision = revision + 1, author_role = ?,
author_member_id = ?, updated_at_us = max(?, updated_at_us), changed_sequence = ?
WHERE channel_id = ? AND revision = ?`, instructionDigest(text), actor.Role, authorMember, now, sequence, channelID, expectedRevision)
		}
		if err != nil {
			return fmt.Errorf("update channel instruction: %w", err)
		}
		result, err = getInstructionTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		result.Text = text
		if err := r.appendActivity(ctx, tx, actor, "channel.instructions.update", "channel", channelID); err != nil {
			return err
		}
		// The body goes to its file as the last step before the commit, so a
		// refused write never touches it.
		if err := r.instructions.Write(ChannelInstructionFile(channelID), text); err != nil {
			return fmt.Errorf("write channel instruction file: %w", err)
		}
		return nil
	})
	return result, err
}

func (r *Repository) GetInstruction(ctx context.Context, viewer EventViewer, channelID string) (Instruction, error) {
	if _, err := readableChannel(ctx, r.store.DB(), viewer, channelID); err != nil {
		return Instruction{}, err
	}
	instruction, err := scanInstructionRow(r.store.DB().QueryRowContext(ctx, instructionSelect+" WHERE channel_id = ?", channelID))
	if err == nil {
		r.hydrateInstruction(&instruction)
	}
	return instruction, err
}

const channelSelect = `SELECT channel_id, name, description, is_global, status,
revision, created_at_us, updated_at_us, archived_at_us, kind, private_member_id FROM channels`

func scanChannel(row rowScanner) (Channel, error) {
	var channel Channel
	var description, privateMember sql.NullString
	var global int
	var created, updated int64
	var archived sql.NullInt64
	if err := row.Scan(&channel.ID, &channel.Name, &description, &global, &channel.Status,
		&channel.Revision, &created, &updated, &archived, &channel.Kind, &privateMember); err != nil {
		return Channel{}, fmt.Errorf("scan channel: %w", err)
	}
	channel.PrivateMemberID = privateMember.String
	channel.Description = description.String
	channel.Global = global == 1
	channel.CreatedAt = fromUnixMicro(created)
	channel.UpdatedAt = fromUnixMicro(updated)
	channel.ArchivedAt = nullableTime(archived)
	return channel, nil
}

func getChannelRow(row *sql.Row) (Channel, error) {
	channel, err := scanChannel(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Channel{}, ErrNotFound
	}
	return channel, err
}

func getChannelTx(ctx context.Context, tx *sql.Tx, channelID string) (Channel, error) {
	return getChannelRow(tx.QueryRowContext(ctx, channelSelect+" WHERE channel_id = ?", channelID))
}

func getGlobalChannelTx(ctx context.Context, tx *sql.Tx) (Channel, error) {
	return getChannelRow(tx.QueryRowContext(ctx, channelSelect+" WHERE is_global = 1"))
}

const instructionSelect = `SELECT channel_id, instruction_digest, revision,
author_role, author_member_id, updated_at_us FROM channel_instructions`

func scanInstructionRow(row *sql.Row) (Instruction, error) {
	var instruction Instruction
	var author sql.NullString
	var updated int64
	var digest string
	if err := row.Scan(&instruction.ChannelID, &digest, &instruction.Revision,
		&instruction.AuthorRole, &author, &updated); errors.Is(err, sql.ErrNoRows) {
		return Instruction{}, ErrNotFound
	} else if err != nil {
		return Instruction{}, fmt.Errorf("scan channel instruction: %w", err)
	}
	instruction.AuthorMemberID = author.String
	instruction.UpdatedAt = fromUnixMicro(updated)
	return instruction, nil
}

func getInstructionTx(ctx context.Context, tx *sql.Tx, channelID string) (Instruction, error) {
	return scanInstructionRow(tx.QueryRowContext(ctx, instructionSelect+" WHERE channel_id = ?", channelID))
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

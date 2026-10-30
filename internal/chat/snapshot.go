package chat

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/4piu/agent-teamup/internal/storage"
)

// ReadDurableSnapshot returns one transactionally consistent durable room
// view. It excludes message history and logical-session rows. Member is an
// internal domain type; transport projection must remove its continuity and
// session-derived fields and compose lease-aware live state separately.
func (r *Repository) ReadDurableSnapshot(ctx context.Context, viewer EventViewer) (DurableSnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return DurableSnapshot{}, fmt.Errorf("begin durable snapshot: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	snapshot := DurableSnapshot{
		ProjectID: r.store.ProjectID(),
		Members:   []Member{}, Channels: []Channel{},
		Cohorts: []ChannelCohort{}, Instructions: []Instruction{}, EnabledServices: []EnabledService{},
	}
	snapshot.RoomInstructions, err = r.readRoomInstructions(ctx, tx, r.store.ProjectID())
	if err != nil {
		return DurableSnapshot{}, err
	}
	snapshot.ThroughSequence, err = storage.ProjectSequenceWatermark(ctx, tx)
	if err != nil {
		return DurableSnapshot{}, err
	}

	memberRows, err := tx.QueryContext(ctx, memberSelect+" WHERE m.status='active' AND m.kind<>'system' ORDER BY m.created_at_us, m.member_id")
	if err != nil {
		return DurableSnapshot{}, fmt.Errorf("read snapshot members: %w", err)
	}
	for memberRows.Next() {
		member, scanErr := scanMember(memberRows)
		if scanErr != nil {
			memberRows.Close()
			return DurableSnapshot{}, scanErr
		}
		snapshot.Members = append(snapshot.Members, member)
	}
	if err := closeRows(memberRows, "snapshot members"); err != nil {
		return DurableSnapshot{}, err
	}
	online, err := r.onlineMemberIDsLocked(ctx, tx)
	if err != nil {
		return DurableSnapshot{}, err
	}
	for index := range snapshot.Members {
		snapshot.Members[index].Online = online[snapshot.Members[index].ID]
		if err := r.projectMemberLocked(ctx, tx, &snapshot.Members[index]); err != nil {
			return DurableSnapshot{}, err
		}
	}

	predicate, args := readableChannelSQL("channels", viewer)
	channelRows, err := tx.QueryContext(ctx, channelSelect+" WHERE "+predicate+" ORDER BY is_global DESC, name, channel_id", args...)
	if err != nil {
		return DurableSnapshot{}, fmt.Errorf("read snapshot channels: %w", err)
	}
	for channelRows.Next() {
		channel, scanErr := scanChannel(channelRows)
		if scanErr != nil {
			channelRows.Close()
			return DurableSnapshot{}, scanErr
		}
		snapshot.Channels = append(snapshot.Channels, channel)
	}
	if err := closeRows(channelRows, "snapshot channels"); err != nil {
		return DurableSnapshot{}, err
	}

	predicate, args = readableChannelSQL("c", viewer)
	cohortRows, err := tx.QueryContext(ctx, `SELECT c.channel_id, cm.member_id
FROM channels c LEFT JOIN channel_cohort_members cm ON cm.channel_id = c.channel_id
WHERE `+predicate+` AND (cm.member_id IS NULL OR cm.member_id IN (SELECT member_id FROM members WHERE kind<>'system')) ORDER BY c.is_global DESC, c.name, c.channel_id, cm.member_id`, args...)
	if err != nil {
		return DurableSnapshot{}, fmt.Errorf("read snapshot cohorts: %w", err)
	}
	var lastChannel string
	for cohortRows.Next() {
		var channelID string
		var memberID sql.NullString
		if err := cohortRows.Scan(&channelID, &memberID); err != nil {
			cohortRows.Close()
			return DurableSnapshot{}, fmt.Errorf("scan snapshot cohort: %w", err)
		}
		if channelID != lastChannel {
			snapshot.Cohorts = append(snapshot.Cohorts, ChannelCohort{ChannelID: channelID, MemberIDs: []string{}})
			lastChannel = channelID
		}
		if memberID.Valid {
			index := len(snapshot.Cohorts) - 1
			snapshot.Cohorts[index].MemberIDs = append(snapshot.Cohorts[index].MemberIDs, memberID.String)
		}
	}
	if err := closeRows(cohortRows, "snapshot cohorts"); err != nil {
		return DurableSnapshot{}, err
	}

	predicate, args = readableChannelSQL("c", viewer)
	instructionRows, err := tx.QueryContext(ctx, instructionSelect+" WHERE EXISTS(SELECT 1 FROM channels c WHERE c.channel_id=channel_instructions.channel_id AND "+predicate+") ORDER BY channel_id", args...)
	if err != nil {
		return DurableSnapshot{}, fmt.Errorf("read snapshot instructions: %w", err)
	}
	for instructionRows.Next() {
		var instruction Instruction
		var author sql.NullString
		var updated int64
		var digest string
		if err := instructionRows.Scan(&instruction.ChannelID, &digest, &instruction.Revision,
			&instruction.AuthorRole, &author, &updated); err != nil {
			instructionRows.Close()
			return DurableSnapshot{}, fmt.Errorf("scan snapshot instruction: %w", err)
		}
		instruction.AuthorMemberID = author.String
		instruction.UpdatedAt = fromUnixMicro(updated)
		r.hydrateInstruction(&instruction)
		snapshot.Instructions = append(snapshot.Instructions, instruction)
	}
	if err := closeRows(instructionRows, "snapshot instructions"); err != nil {
		return DurableSnapshot{}, err
	}

	serviceRows, err := tx.QueryContext(ctx, `SELECT service_id, plugin_id, revision
FROM plugin_enablements
WHERE enabled = 1 AND component_kind = 'service'
ORDER BY service_id`)
	if err != nil {
		return DurableSnapshot{}, fmt.Errorf("read snapshot enabled services: %w", err)
	}
	for serviceRows.Next() {
		var service EnabledService
		if err := serviceRows.Scan(&service.ServiceID, &service.PluginID, &service.Revision); err != nil {
			serviceRows.Close()
			return DurableSnapshot{}, fmt.Errorf("scan snapshot enabled service: %w", err)
		}
		snapshot.EnabledServices = append(snapshot.EnabledServices, service)
	}
	if err := closeRows(serviceRows, "snapshot enabled services"); err != nil {
		return DurableSnapshot{}, err
	}

	if err := tx.Commit(); err != nil {
		return DurableSnapshot{}, fmt.Errorf("commit durable snapshot: %w", err)
	}
	return snapshot, nil
}

func closeRows(rows *sql.Rows, name string) error {
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate %s: %w", name, err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	return nil
}

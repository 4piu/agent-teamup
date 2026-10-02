package chat

import (
	"context"
	"database/sql"
	"fmt"
)

// ReadDurableSnapshot returns one transactionally consistent durable room
// view. It excludes message history and logical-session rows. Member is an
// internal domain type; transport projection must remove its continuity and
// session-derived fields and compose lease-aware live state separately.
func (r *Repository) ReadDurableSnapshot(ctx context.Context) (DurableSnapshot, error) {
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
		Cohorts: []ChannelCohort{}, Instructions: []Instruction{}, EnabledServices: []EnabledService{}, InboxCursors: map[string]int64{},
	}
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(sequence), 0) FROM durable_events").Scan(&snapshot.ThroughSequence); err != nil {
		return DurableSnapshot{}, fmt.Errorf("read snapshot watermark: %w", err)
	}

	memberRows, err := tx.QueryContext(ctx, memberSelect+" WHERE m.status='active' ORDER BY m.created_at_us, m.member_id")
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

	channelRows, err := tx.QueryContext(ctx, channelSelect+" ORDER BY is_global DESC, name, channel_id")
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

	cohortRows, err := tx.QueryContext(ctx, `SELECT c.channel_id, cm.member_id
FROM channels c LEFT JOIN channel_cohort_members cm ON cm.channel_id = c.channel_id
ORDER BY c.is_global DESC, c.name, c.channel_id, cm.member_id`)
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

	instructionRows, err := tx.QueryContext(ctx, instructionSelect+" ORDER BY channel_id")
	if err != nil {
		return DurableSnapshot{}, fmt.Errorf("read snapshot instructions: %w", err)
	}
	for instructionRows.Next() {
		var instruction Instruction
		var author sql.NullString
		var updated int64
		if err := instructionRows.Scan(&instruction.ChannelID, &instruction.Text, &instruction.Revision,
			&instruction.AuthorRole, &author, &updated); err != nil {
			instructionRows.Close()
			return DurableSnapshot{}, fmt.Errorf("scan snapshot instruction: %w", err)
		}
		instruction.AuthorMemberID = author.String
		instruction.UpdatedAt = fromUnixMicro(updated)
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

	cursorRows, err := tx.QueryContext(ctx, "SELECT member_id, through_sequence FROM inbox_cursors ORDER BY member_id")
	if err != nil {
		return DurableSnapshot{}, fmt.Errorf("read snapshot inbox cursors: %w", err)
	}
	for cursorRows.Next() {
		var memberID string
		var sequence int64
		if err := cursorRows.Scan(&memberID, &sequence); err != nil {
			cursorRows.Close()
			return DurableSnapshot{}, fmt.Errorf("scan snapshot inbox cursor: %w", err)
		}
		snapshot.InboxCursors[memberID] = sequence
	}
	if err := closeRows(cursorRows, "snapshot inbox cursors"); err != nil {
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

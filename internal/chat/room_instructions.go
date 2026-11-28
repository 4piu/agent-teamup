package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

const MaxRoomInstructionBytes = 64 << 10

// RoomInstructions returns current room policy. As with channel/history reads,
// its transport must first enforce ordinary authenticated room-read authority.
func (r *Repository) RoomInstructions(ctx context.Context) (RoomInstructions, error) {
	return r.readRoomInstructions(ctx, r.store.DB(), r.store.ProjectID())
}

func (r *Repository) readRoomInstructions(ctx context.Context, q queryer, roomID string) (RoomInstructions, error) {
	result := RoomInstructions{RoomID: roomID}
	var author sql.NullString
	var updated int64
	var digest string
	err := q.QueryRowContext(ctx, `SELECT instruction_digest, revision, author_role, author_member_id, updated_at_us
FROM room_instructions WHERE singleton = 1`).Scan(&digest, &result.Revision, &result.AuthorRole, &author, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return RoomInstructions{}, fmt.Errorf("read room instructions: %w", err)
	}
	result.AuthorMemberID = author.String
	result.UpdatedAt = fromUnixMicro(updated)
	result.Text = r.instructionText(RoomInstructionFile)
	return result, nil
}

// UpdateRoomInstructions replaces the full policy under operator/coordinator CAS.
// A missing record is explicit revision zero, not a request to seed defaults.
func (r *Repository) UpdateRoomInstructions(ctx context.Context, actor Actor, expectedRevision int64, text string) (RoomInstructions, error) {
	if expectedRevision < 0 || expectedRevision == math.MaxInt64 || !utf8.ValidString(text) || len(text) > MaxRoomInstructionBytes || (text != "" && strings.TrimSpace(text) == "") {
		return RoomInstructions{}, fmt.Errorf("%w: invalid room instruction revision or text", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result RoomInstructions
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
			return err
		}
		current, err := r.readRoomInstructions(ctx, tx, r.store.ProjectID())
		if err != nil {
			return err
		}
		if current.Revision != expectedRevision {
			return ErrStaleRevision
		}
		now := r.now().UnixMicro()
		nextRevision := expectedRevision + 1
		sequence, err := r.appendEventSequence(ctx, tx, actor, "room.instructions.updated", "room", current.RoomID, &nextRevision)
		if err != nil {
			return err
		}
		if expectedRevision == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO room_instructions(singleton, instruction_digest, revision, author_role, author_member_id, updated_at_us, changed_sequence)
VALUES(1, ?, 1, ?, ?, ?, ?)`, instructionDigest(text), string(actor.Role), nullableText(actor.MemberID), now, sequence)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE room_instructions SET instruction_digest = ?, revision = revision + 1,
author_role = ?, author_member_id = ?, updated_at_us = max(updated_at_us, ?), changed_sequence = ?
WHERE singleton = 1 AND revision = ?`, instructionDigest(text), string(actor.Role), nullableText(actor.MemberID), now, sequence, expectedRevision)
		}
		if err != nil {
			return fmt.Errorf("update room instructions: %w", err)
		}
		result, err = r.readRoomInstructions(ctx, tx, r.store.ProjectID())
		if err != nil {
			return err
		}
		// The body goes to its file as the last step before the commit, so a
		// refused write never touches it. A crash between this and the commit
		// leaves a file the next sync records as an edit.
		if err := r.instructions.Write(RoomInstructionFile, text); err != nil {
			return fmt.Errorf("write room instruction file: %w", err)
		}
		result.Text = text
		return nil
	})
	return result, err
}

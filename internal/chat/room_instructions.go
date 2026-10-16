package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// DefaultRoomInstructions is initialized only with a genuinely new room.
const DefaultRoomInstructions = "communicate assignments/results/decisions/blockers/actionable questions; consolidate related information; address only people who need to act; no courtesy acknowledgment or standing-by messages; batch tool acknowledgments only after handling; continue authorized work without repeated permission requests; disclose failures/necessary handoffs; batch independent operations, avoid model-driven polling, and keep context task-focused."

const MaxRoomInstructionBytes = 64 << 10

// RoomInstructions returns current room policy. As with channel/history reads,
// its transport must first enforce ordinary authenticated room-read authority.
func (r *Repository) RoomInstructions(ctx context.Context) (RoomInstructions, error) {
	return readRoomInstructions(ctx, r.store.DB(), r.store.ProjectID())
}

func readRoomInstructions(ctx context.Context, q queryer, roomID string) (RoomInstructions, error) {
	result := RoomInstructions{RoomID: roomID}
	var author sql.NullString
	var updated int64
	err := q.QueryRowContext(ctx, `SELECT instruction_text, revision, author_role, author_member_id, updated_at_us
FROM room_instructions WHERE singleton = 1`).Scan(&result.Text, &result.Revision, &result.AuthorRole, &author, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return RoomInstructions{}, fmt.Errorf("read room instructions: %w", err)
	}
	result.AuthorMemberID = author.String
	result.UpdatedAt = fromUnixMicro(updated)
	return result, nil
}

func initializeRoomInstructionsTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	// Only new-project bootstrap calls this; reopening an old room does not seed it.
	_, err := tx.ExecContext(ctx, `INSERT INTO room_instructions(singleton, instruction_text, revision, author_role, updated_at_us)
VALUES(1, ?, 1, 'system', ?)`, DefaultRoomInstructions, now.UnixMicro())
	if err != nil {
		return fmt.Errorf("initialize room instructions: %w", err)
	}
	return nil
}

// UpdateRoomInstructions replaces the full policy under operator-only CAS.
// A missing record is explicit revision zero, not a request to seed defaults.
func (r *Repository) UpdateRoomInstructions(ctx context.Context, actor Actor, expectedRevision int64, text string) (RoomInstructions, error) {
	if expectedRevision < 0 || expectedRevision == math.MaxInt64 || !utf8.ValidString(text) || len(text) > MaxRoomInstructionBytes || (text != "" && strings.TrimSpace(text) == "") {
		return RoomInstructions{}, fmt.Errorf("%w: invalid room instruction revision or text", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result RoomInstructions
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		current, err := readRoomInstructions(ctx, tx, r.store.ProjectID())
		if err != nil {
			return err
		}
		if current.Revision != expectedRevision {
			return ErrStaleRevision
		}
		now := r.now().UnixMicro()
		if expectedRevision == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO room_instructions(singleton, instruction_text, revision, author_role, author_member_id, updated_at_us)
VALUES(1, ?, 1, 'operator', ?, ?)`, text, nullableText(actor.MemberID), now)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE room_instructions SET instruction_text = ?, revision = revision + 1,
author_role = 'operator', author_member_id = ?, updated_at_us = max(updated_at_us, ?) WHERE singleton = 1 AND revision = ?`, text, nullableText(actor.MemberID), now, expectedRevision)
		}
		if err != nil {
			return fmt.Errorf("update room instructions: %w", err)
		}
		result, err = readRoomInstructions(ctx, tx, r.store.ProjectID())
		if err != nil {
			return err
		}
		return r.appendEvent(ctx, tx, actor, "room.instructions.updated", "room", result.RoomID, &result.Revision, nil)
	})
	return result, err
}

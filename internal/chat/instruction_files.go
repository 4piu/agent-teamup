package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// RoomInstructionFile and ChannelInstructionFile name an instruction body
// under the configuration folder. The bodies live in those files; the
// database keeps each instruction's ordered revision and the digest of the
// body it last saw.
const RoomInstructionFile = "instructions/room.md"

func ChannelInstructionFile(channelID string) string {
	return "instructions/channels/" + channelID + ".md"
}

// InstructionFiles is the configuration provider as the repository sees it.
type InstructionFiles interface {
	// Text returns a file's body; ok is false when the file is absent.
	Text(name string) (text string, ok bool)
	// Write replaces a file; empty text deletes it.
	Write(name, text string) error
}

// memoryInstructions holds bodies in memory for a repository built without a
// configuration folder.
type memoryInstructions struct {
	mu    sync.Mutex
	files map[string]string
}

func newMemoryInstructions() *memoryInstructions {
	return &memoryInstructions{files: map[string]string{}}
}

// NewMemoryInstructions returns instruction storage that lives in memory, for
// callers that build a repository without a configuration folder.
func NewMemoryInstructions() InstructionFiles { return newMemoryInstructions() }

func (m *memoryInstructions) Text(name string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	text, ok := m.files[name]
	return text, ok
}

func (m *memoryInstructions) Write(name, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if text == "" {
		delete(m.files, name)
	} else {
		m.files[name] = text
	}
	return nil
}

func instructionDigest(text string) string {
	if text == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (r *Repository) instructionText(name string) string {
	text, _ := r.instructions.Text(name)
	return text
}

// SyncInstructions makes each instruction's revision follow its file: when a
// file's digest differs from the stored one, the revision goes up by one and
// the new digest is stored, with the same event an edit through the room
// would send. A missing or empty file means cleared. It is called at start
// and after every reload.
func (r *Repository) SyncInstructions(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.withWrite(ctx, func(tx *sql.Tx) error {
		now := r.now().UnixMicro()
		var stored sql.NullString
		var revision int64
		err := tx.QueryRowContext(ctx, "SELECT instruction_digest, revision FROM room_instructions WHERE singleton = 1").Scan(&stored, &revision)
		have := !errors.Is(err, sql.ErrNoRows)
		if err != nil && have {
			return fmt.Errorf("read room instruction digest: %w", err)
		}
		want := instructionDigest(r.instructionText(RoomInstructionFile))
		switch {
		case !have && want != "":
			if _, err := tx.ExecContext(ctx, `INSERT INTO room_instructions(singleton, instruction_digest, revision, author_role, updated_at_us)
VALUES(1, ?, 1, 'operator', ?)`, want, now); err != nil {
				return fmt.Errorf("record room instruction: %w", err)
			}
			revision = 1
			if err := r.appendEvent(ctx, tx, Actor{}, "room.instructions.updated", "room", r.store.ProjectID(), &revision); err != nil {
				return err
			}
		case have && stored.String != want:
			if _, err := tx.ExecContext(ctx, `UPDATE room_instructions SET instruction_digest = ?, revision = revision + 1,
author_role = 'operator', author_member_id = NULL, updated_at_us = max(updated_at_us, ?) WHERE singleton = 1`, want, now); err != nil {
				return fmt.Errorf("record room instruction: %w", err)
			}
			revision++
			if err := r.appendEvent(ctx, tx, Actor{}, "room.instructions.updated", "room", r.store.ProjectID(), &revision); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT c.channel_id, i.instruction_digest, i.revision
FROM channels c LEFT JOIN channel_instructions i ON i.channel_id = c.channel_id WHERE NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=c.channel_id) ORDER BY c.channel_id`)
		if err != nil {
			return fmt.Errorf("read channel instruction digests: %w", err)
		}
		type row struct {
			id       string
			stored   sql.NullString
			revision sql.NullInt64
		}
		var channels []row
		for rows.Next() {
			var c row
			if err := rows.Scan(&c.id, &c.stored, &c.revision); err != nil {
				rows.Close()
				return fmt.Errorf("scan channel instruction digest: %w", err)
			}
			channels = append(channels, c)
		}
		if err := closeRows(rows, "channel instruction digests"); err != nil {
			return err
		}
		sort.Slice(channels, func(i, j int) bool { return channels[i].id < channels[j].id })
		for _, c := range channels {
			want := instructionDigest(r.instructionText(ChannelInstructionFile(c.id)))
			var next int64
			switch {
			case !c.stored.Valid && want == "":
				continue
			case !c.stored.Valid:
				next = 1
				if _, err := tx.ExecContext(ctx, `INSERT INTO channel_instructions(channel_id, instruction_digest, revision, author_role, updated_at_us)
VALUES(?, ?, 1, 'operator', ?)`, c.id, want, now); err != nil {
					return fmt.Errorf("record channel instruction: %w", err)
				}
			case c.stored.String != want:
				next = c.revision.Int64 + 1
				if _, err := tx.ExecContext(ctx, `UPDATE channel_instructions SET instruction_digest = ?, revision = ?,
author_role = 'operator', author_member_id = NULL, updated_at_us = max(updated_at_us, ?) WHERE channel_id = ?`, want, next, now, c.id); err != nil {
					return fmt.Errorf("record channel instruction: %w", err)
				}
			default:
				continue
			}
			if err := r.appendEvent(ctx, tx, Actor{}, "channel.instructions.updated", "channel", c.id, &next); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repository) hydrateInstruction(in *Instruction) {
	in.Text = r.instructionText(ChannelInstructionFile(in.ChannelID))
}

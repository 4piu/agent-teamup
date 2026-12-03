package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// The system actor is constructed only here. Ordinary admission cannot post to
// a private channel; this sender uses the same durable message/receipt path.
const teamupMemberID = "mem_7f3n8j4q2x6r9t0v5w1y2z3a4b"

func (r *Repository) ensurePrivateChannelTx(ctx context.Context, tx *sql.Tx, recipient string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT channel_id FROM channels WHERE private_member_id=?`, recipient).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id, err = r.generateID("chn")
	if err != nil {
		return "", err
	}
	now := r.now().UnixMicro()
	if _, err := tx.ExecContext(ctx, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us,kind,private_member_id) VALUES(?,'Teamup',0,'active',?,?,'private_mail',?)`, id, now, now, recipient); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cohort_members(channel_id,member_id,added_at_us) VALUES(?,?,?)`, id, recipient, now); err != nil {
		return "", err
	}
	one := int64(1)
	sequence, err := r.appendEventSequence(ctx, tx, Actor{}, "channel.created", "channel", id, &one)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE durable_events SET target_member_id=? WHERE sequence=?`, recipient, sequence); err != nil {
		return "", fmt.Errorf("target private channel creation: %w", err)
	}
	return id, nil
}

func (r *Repository) sendTeamupMailTx(ctx context.Context, tx *sql.Tx, recipient, regarding, prefix, excerpt string) error {
	return r.sendTeamupMailSuffixTx(ctx, tx, recipient, regarding, prefix, excerpt, "")
}

// sendTeamupMailSuffixTx is sendTeamupMailTx with fixed text after the excerpt.
func (r *Repository) sendTeamupMailSuffixTx(ctx context.Context, tx *sql.Tx, recipient, regarding, prefix, excerpt, suffix string) error {
	channel, err := r.ensurePrivateChannelTx(ctx, tx, recipient)
	if err != nil {
		return err
	}
	key, err := r.generateID("msg")
	if err != nil {
		return err
	}
	prepared, err := prepareMessageRequest(SendMessageRequest{ChannelID: channel, RecipientIDs: []string{recipient}, ContentFormat: "text/plain", ContentText: prefix + excerptText(excerpt, int(r.settings.Get().ExcerptBytes)) + suffix, Priority: "normal", IdempotencyKey: key})
	if err != nil {
		return err
	}
	sender, err := getMemberTx(ctx, tx, teamupMemberID, "")
	if err != nil {
		return err
	}
	result, err := r.admitMessageTx(ctx, tx, prepared, messageAdmission{actor: Actor{MemberID: teamupMemberID, Role: "system"}, sender: sender, digest: prepared.digest})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE messages SET regarding_message_id=?,regarding_excerpt_at=? WHERE message_id=?`, regarding, len(prefix), result.Message.ID); err != nil {
		return fmt.Errorf("record Teamup mail reference: %w", err)
	}
	return nil
}

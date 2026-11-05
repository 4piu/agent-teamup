package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrTeamupMail refuses an ordinary post to a member's own private mail.
var ErrTeamupMail = errors.New("Messages from Teamup can't be answered.")

// canReadChannel is the shared channel-kind rule. Each caller also retains
// its existing room-channel rules.
func canReadChannel(viewer EventViewer, channel Channel) bool {
	return channel.Kind == "room" || channel.Kind == "private_mail" && viewer.Kind != ViewerService && viewer.MemberID != "" && channel.PrivateMemberID == viewer.MemberID
}

// alias is an internal, fixed SQL identifier, never request input.
func readableChannelSQL(alias string, viewer EventViewer) (string, []any) {
	if viewer.Kind == ViewerService || viewer.MemberID == "" {
		return liveChannelSQL(alias) + " AND " + alias + ".kind = 'room'", nil
	}
	return liveChannelSQL(alias) + " AND (" + alias + ".kind = 'room' OR " + alias + ".private_member_id = ?)", []any{viewer.MemberID}
}

// liveChannelSQL excludes a logically deleted channel before its rows are purged.
func liveChannelSQL(alias string) string {
	return "NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=" + alias + ".channel_id)"
}

func channelDeleting(ctx context.Context, db queryer, id string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM channel_deletions WHERE channel_id=?)", id).Scan(&n)
	return n != 0, err
}

func readableMessage(ctx context.Context, db queryer, viewer EventViewer, messageID string) error {
	predicate, args := readableChannelSQL("c", viewer)
	args = append([]any{messageID}, args...)
	var exists int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM messages m JOIN channels c ON c.channel_id=m.channel_id WHERE m.message_id=? AND `+predicate, args...).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func readableChannel(ctx context.Context, db queryer, viewer EventViewer, channelID string) (Channel, error) {
	channel, err := getChannelRow(db.QueryRowContext(ctx, channelSelect+" WHERE channel_id=? AND "+liveChannelSQL("channels"), channelID))
	if err == nil && !canReadChannel(viewer, channel) {
		return Channel{}, ErrNotFound
	}
	return channel, err
}

func viewerFromActor(actor Actor) EventViewer {
	kind := ViewerPerson
	if actor.Role == "agent" {
		kind = ViewerAgent
	}
	if actor.Role == "service" {
		kind = ViewerService
	}
	return EventViewer{MemberID: actor.MemberID, ServiceID: actor.ServiceID, Kind: kind}
}

// Private channels cannot be administered by a room member or service.
func mutableChannel(ctx context.Context, db queryer, channelID string) error {
	channel, err := getChannelRow(db.QueryRowContext(ctx, channelSelect+" WHERE channel_id=? AND "+liveChannelSQL("channels"), channelID))
	if err != nil {
		return err
	}
	if channel.Kind != "room" {
		return ErrNotFound
	}
	return nil
}

func targetMessageEvent(ctx context.Context, tx *sql.Tx, messageID string, sequence int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE durable_events SET target_member_id=(SELECT c.private_member_id FROM messages m JOIN channels c ON c.channel_id=m.channel_id WHERE m.message_id=? AND c.kind='private_mail') WHERE sequence=?`, messageID, sequence)
	return err
}

// unreadableAttachmentTotals counts the current attachments, and their bytes,
// in channels the viewer can't read: only private mail channels, so the walk
// goes from the few non-room channels and not from every attachment.
func unreadableAttachmentTotals(ctx context.Context, db queryer, viewer EventViewer) (count, bytes int64, err error) {
	readable, args := readableChannelSQL("c", viewer)
	err = db.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(a.size_bytes), 0)
FROM channels c CROSS JOIN messages m INDEXED BY messages_by_channel_sequence
CROSS JOIN message_attachments a ON a.message_id = m.message_id AND a.removed_at_us IS NULL
WHERE m.channel_id = c.channel_id AND (c.kind <> 'room' OR NOT (`+liveChannelSQL("c")+`)) AND NOT (`+readable+`)`, args...).Scan(&count, &bytes)
	return count, bytes, err
}

// All identifiers and predicates are fixed by the callers. Only the one
// operation key being replayed is considered, never the channel's history.
func discardDeletingMessageRequest(ctx context.Context, tx *sql.Tx, table, messageColumn, keyPredicate string, args ...any) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE "+keyPredicate+" AND EXISTS(SELECT 1 FROM messages m JOIN channel_deletions cd ON cd.channel_id=m.channel_id WHERE m.message_id="+table+"."+messageColumn+")", args...)
	if err != nil {
		return fmt.Errorf("discard deleted message request: %w", err)
	}
	return nil
}

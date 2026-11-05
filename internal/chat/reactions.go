package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/emoji"
	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	ReactionAdd    = "reaction.add"
	ReactionRemove = "reaction.remove"

	// reactionSummaryMembers is how many reactors a summary names.
	reactionSummaryMembers = 3
)

// ReactionRequest adds or removes the caller's one emoji on one message.
type ReactionRequest struct {
	MessageID      string
	Emoji          string
	IdempotencyKey string
}

// ReactionReceipt is the outcome of one reaction request. Changed is false for
// a no-op; ReactionsSequence is the message's reaction state after it, 0 only
// if the message never had a reaction. A replay returns the original receipt.
type ReactionReceipt struct {
	MessageID         string
	Emoji             string
	Changed           bool
	ReactionsSequence int64
	Replayed          bool
}

// MessageReactions is the first page of a message's emoji summaries, as every
// message read carries it. Sequence orders copies: equal sequences mean equal
// reaction state; only ReactedByCaller depends on the reader.
type MessageReactions struct {
	Sequence   int64
	Items      []ReactionSummary
	MoreEmoji  int64
	NextCursor string
}

type ReactionSummary struct {
	Emoji           string
	Count           int64
	ReactedByCaller bool
	MemberIDs       []string
	MoreMembers     int64
}

// ReactionSummaryPage is one page of a message's emoji, in emoji order.
type ReactionSummaryPage struct {
	Sequence   int64
	Items      []ReactionSummary
	NextCursor string
}

// ReactorPage is one page of the members who reacted with one emoji.
type ReactorPage struct {
	Sequence   int64
	Items      []Reactor
	NextCursor string
}

type Reactor struct {
	MemberID    string
	DisplayName string
	Membership  MemberStatus
	CreatedAt   time.Time
}

// ReactionFilter selects a listing: a message's emoji summaries, or with
// Emoji that emoji's reactors.
type ReactionFilter struct {
	MessageID string
	Emoji     string
	Cursor    string
	Limit     int
	// Viewer is the reading member, for ReactedByCaller; empty for none.
	Viewer EventViewer
}

// AddReaction adds the caller's emoji to a message. Adding one that is
// already there is a successful no-op.
func (r *Repository) AddReaction(ctx context.Context, actor Actor, request ReactionRequest) (ReactionReceipt, error) {
	return r.changeReaction(ctx, actor, ReactionAdd, request)
}

// RemoveReaction removes the caller's emoji from a message. Removing one that
// is not there is a successful no-op.
func (r *Repository) RemoveReaction(ctx context.Context, actor Actor, request ReactionRequest) (ReactionReceipt, error) {
	return r.changeReaction(ctx, actor, ReactionRemove, request)
}

func (r *Repository) changeReaction(ctx context.Context, actor Actor, operation string, request ReactionRequest) (ReactionReceipt, error) {
	if err := identity.Validate(request.MessageID, "msg"); err != nil {
		return ReactionReceipt{}, ErrNotFound
	}
	if !emoji.Valid(request.Emoji) {
		return ReactionReceipt{}, ErrInvalidEmoji
	}
	if err := validateIdempotencyKey(request.IdempotencyKey); err != nil {
		return ReactionReceipt{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	encoded, err := json.Marshal([]string{operation, request.MessageID, request.Emoji})
	if err != nil {
		return ReactionReceipt{}, err
	}
	digest := sha256.Sum256(encoded)

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return ReactionReceipt{}, err
	}
	var receipt ReactionReceipt
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := readableMessage(ctx, tx, viewerFromActor(actor), request.MessageID); err != nil {
			return err
		}
		member, err := r.authorizeMessageSender(ctx, tx, actor)
		if err != nil {
			return err
		}
		scope := "member:" + member.ID
		// An exact replay answers before any current-state check, for as long
		// as its ledger row exists; a channel delete removes it.
		replayed, found, err := r.findReactionReplayTx(ctx, tx, scope, operation, request.IdempotencyKey, digest)
		if err != nil || found {
			receipt = replayed
			return err
		}
		var channelID, status string
		err = tx.QueryRowContext(ctx, `SELECT c.channel_id, c.status FROM messages m
JOIN channels c ON c.channel_id = m.channel_id WHERE m.message_id = ?`, request.MessageID).Scan(&channelID, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read reaction message: %w", err)
		}
		if _, deleting := r.deletingChannels[channelID]; deleting {
			return ErrChannelBusy
		}
		if status != "active" {
			return ErrChannelArchived
		}
		receipt = ReactionReceipt{MessageID: request.MessageID, Emoji: request.Emoji}
		if receipt.ReactionsSequence, err = reactionSequenceTx(ctx, tx, request.MessageID); err != nil {
			return err
		}
		var present int
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM message_reactions
WHERE message_id = ? AND member_id = ? AND emoji = ?`, request.MessageID, member.ID, request.Emoji).Scan(&present)
		if err != nil {
			return fmt.Errorf("read reaction: %w", err)
		}
		now := r.now().UnixMicro()
		if (operation == ReactionAdd) != (present == 1) {
			sequence, err := r.appendEventSequence(ctx, tx, actor, "message.reactions.updated", "message", request.MessageID, nil)
			if err != nil {
				return err
			}
			if operation == ReactionAdd {
				_, err = tx.ExecContext(ctx, `INSERT INTO message_reactions(message_id, member_id, emoji, created_at_us, event_sequence)
VALUES(?, ?, ?, ?, ?)`, request.MessageID, member.ID, request.Emoji, now, sequence)
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM message_reactions
WHERE message_id = ? AND member_id = ? AND emoji = ?`, request.MessageID, member.ID, request.Emoji)
			}
			if err != nil {
				return fmt.Errorf("change reaction: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO message_reaction_state(message_id, sequence) VALUES(?, ?)
ON CONFLICT(message_id) DO UPDATE SET sequence = excluded.sequence`, request.MessageID, sequence); err != nil {
				return fmt.Errorf("record reaction state: %w", err)
			}
			receipt.Changed, receipt.ReactionsSequence = true, sequence
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO reaction_requests(
project_id, actor_scope, operation, idempotency_key, request_digest_sha256,
message_id, emoji, changed, reactions_sequence, created_at_us
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.store.ProjectID(), scope, operation, request.IdempotencyKey, digest[:],
			request.MessageID, request.Emoji, receipt.Changed, receipt.ReactionsSequence, now); err != nil {
			return fmt.Errorf("record reaction request: %w", err)
		}
		return nil
	})
	return receipt, err
}

func (r *Repository) findReactionReplayTx(ctx context.Context, tx *sql.Tx, scope, operation, key string, digest [sha256.Size]byte) (ReactionReceipt, bool, error) {
	if err := discardDeletingMessageRequest(ctx, tx, "reaction_requests", "message_id", "project_id=? AND actor_scope=? AND operation=? AND idempotency_key=?", r.store.ProjectID(), scope, operation, key); err != nil {
		return ReactionReceipt{}, false, err
	}
	var stored []byte
	receipt := ReactionReceipt{Replayed: true}
	err := tx.QueryRowContext(ctx, `SELECT request_digest_sha256, message_id, emoji, changed, reactions_sequence
FROM reaction_requests WHERE project_id = ? AND actor_scope = ? AND operation = ? AND idempotency_key = ?`,
		r.store.ProjectID(), scope, operation, key).Scan(&stored, &receipt.MessageID, &receipt.Emoji, &receipt.Changed, &receipt.ReactionsSequence)
	if errors.Is(err, sql.ErrNoRows) {
		return ReactionReceipt{}, false, nil
	}
	if err != nil {
		return ReactionReceipt{}, false, fmt.Errorf("read reaction request: %w", err)
	}
	if string(stored) != string(digest[:]) {
		return ReactionReceipt{}, false, ErrIdempotencyConflict
	}
	return receipt, true, nil
}

func reactionSequenceTx(ctx context.Context, database queryer, messageID string) (int64, error) {
	var sequence int64
	err := database.QueryRowContext(ctx, `SELECT sequence FROM message_reaction_state WHERE message_id = ?`, messageID).Scan(&sequence)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read reaction state: %w", err)
	}
	return sequence, nil
}

// reactionCursor is opaque to clients. It binds a continuation to one
// message, one listing and the reaction state its first page was read from.
type reactionCursor struct {
	MessageID string `json:"m"`
	Emoji     string `json:"e,omitempty"`
	Sequence  int64  `json:"s"`
	At        int64  `json:"t"`
	Key       string `json:"k"`
}

func encodeReactionCursor(cursor reactionCursor) string {
	encoded, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

// decodeReactionCursor refuses a malformed or foreign cursor as an invalid
// request, and one from a different reaction state as ErrReactionsChanged.
func decodeReactionCursor(value string, filter ReactionFilter, sequence int64) (*reactionCursor, error) {
	if value == "" {
		return nil, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	var cursor reactionCursor
	if err != nil || json.Unmarshal(decoded, &cursor) != nil || cursor.Key == "" {
		return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	if cursor.MessageID != filter.MessageID || cursor.Emoji != filter.Emoji {
		return nil, fmt.Errorf("%w: the cursor belongs to a different message or listing", ErrInvalidRequest)
	}
	if cursor.Sequence != sequence {
		return nil, ErrReactionsChanged
	}
	return &cursor, nil
}

// ListReactionSummaries pages a message's emoji summaries in emoji order.
// Within one reaction state paging is exact; a cursor from an earlier state
// fails with ErrReactionsChanged and the listing restarts from page 1.
func (r *Repository) ListReactionSummaries(ctx context.Context, filter ReactionFilter) (ReactionSummaryPage, error) {
	filter.Emoji = ""
	var page ReactionSummaryPage
	err := r.readReactions(ctx, &filter, func(tx *sql.Tx, sequence int64, cursor *reactionCursor) (err error) {
		page, err = reactionSummaryPageTx(ctx, tx, filter, sequence, cursor)
		return err
	})
	return page, err
}

// ListReactors pages the members who reacted with one emoji, in reactor
// order, under the same cursor rules as ListReactionSummaries.
func (r *Repository) ListReactors(ctx context.Context, filter ReactionFilter) (ReactorPage, error) {
	if !emoji.Valid(filter.Emoji) {
		return ReactorPage{}, ErrInvalidEmoji
	}
	var page ReactorPage
	err := r.readReactions(ctx, &filter, func(tx *sql.Tx, sequence int64, cursor *reactionCursor) (err error) {
		page, err = reactorPageTx(ctx, tx, filter, sequence, cursor)
		return err
	})
	return page, err
}

// readReactions validates a listing and runs it in one read transaction with
// the message's current reaction state and decoded cursor.
func (r *Repository) readReactions(ctx context.Context, filter *ReactionFilter, read func(*sql.Tx, int64, *reactionCursor) error) error {
	if err := identity.Validate(filter.MessageID, "msg"); err != nil {
		return ErrNotFound
	}
	if filter.Limit == 0 {
		filter.Limit = defaultHistoryLimit
	}
	if filter.Limit < 1 || filter.Limit > maxHistoryLimit {
		return fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidRequest, maxHistoryLimit)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := readableMessage(ctx, tx, filter.Viewer, filter.MessageID); err != nil {
		return err
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM messages WHERE message_id = ?`, filter.MessageID).Scan(&exists); err != nil {
		return fmt.Errorf("read reaction message: %w", err)
	}
	if exists == 0 {
		return ErrNotFound
	}
	sequence, err := reactionSequenceTx(ctx, tx, filter.MessageID)
	if err != nil {
		return err
	}
	cursor, err := decodeReactionCursor(filter.Cursor, *filter, sequence)
	if err != nil {
		return err
	}
	if err := read(tx, sequence, cursor); err != nil {
		return err
	}
	return tx.Commit()
}

// reactionSummaryPageTx reads emoji in order of their earliest current
// reaction, ties by the emoji's UTF-8 bytes.
func reactionSummaryPageTx(ctx context.Context, database queryer, filter ReactionFilter, sequence int64, cursor *reactionCursor) (ReactionSummaryPage, error) {
	query := `SELECT emoji, min(created_at_us) AS first_at, count(*) FROM message_reactions
WHERE message_id = ? GROUP BY emoji`
	args := []any{filter.MessageID}
	if cursor != nil {
		query += ` HAVING first_at > ? OR (first_at = ? AND emoji > ?)`
		args = append(args, cursor.At, cursor.At, cursor.Key)
	}
	query += ` ORDER BY first_at, emoji LIMIT ?`
	args = append(args, filter.Limit+1)
	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		return ReactionSummaryPage{}, fmt.Errorf("list reaction summaries: %w", err)
	}
	type row struct {
		summary ReactionSummary
		firstAt int64
	}
	var read []row
	for rows.Next() {
		var item row
		if err := rows.Scan(&item.summary.Emoji, &item.firstAt, &item.summary.Count); err != nil {
			rows.Close()
			return ReactionSummaryPage{}, fmt.Errorf("scan reaction summary: %w", err)
		}
		read = append(read, item)
	}
	if err := rows.Close(); err != nil {
		return ReactionSummaryPage{}, fmt.Errorf("list reaction summaries: %w", err)
	}
	page := ReactionSummaryPage{Sequence: sequence, Items: []ReactionSummary{}}
	if len(read) > filter.Limit {
		read = read[:filter.Limit]
		last := read[len(read)-1]
		page.NextCursor = encodeReactionCursor(reactionCursor{MessageID: filter.MessageID, Sequence: sequence, At: last.firstAt, Key: last.summary.Emoji})
	}
	for _, item := range read {
		summary := item.summary
		if err := fillReactionSummaryTx(ctx, database, filter.MessageID, filter.Viewer.MemberID, &summary); err != nil {
			return ReactionSummaryPage{}, err
		}
		page.Items = append(page.Items, summary)
	}
	return page, nil
}

func fillReactionSummaryTx(ctx context.Context, database queryer, messageID, viewer string, summary *ReactionSummary) error {
	rows, err := database.QueryContext(ctx, `SELECT member_id FROM message_reactions
WHERE message_id = ? AND emoji = ? ORDER BY created_at_us, member_id LIMIT ?`, messageID, summary.Emoji, reactionSummaryMembers)
	if err != nil {
		return fmt.Errorf("list reaction members: %w", err)
	}
	summary.MemberIDs = []string{}
	for rows.Next() {
		var memberID string
		if err := rows.Scan(&memberID); err != nil {
			rows.Close()
			return fmt.Errorf("scan reaction member: %w", err)
		}
		summary.MemberIDs = append(summary.MemberIDs, memberID)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("list reaction members: %w", err)
	}
	summary.MoreMembers = summary.Count - int64(len(summary.MemberIDs))
	if viewer != "" {
		var mine int
		if err := database.QueryRowContext(ctx, `SELECT count(*) FROM message_reactions
WHERE message_id = ? AND emoji = ? AND member_id = ?`, messageID, summary.Emoji, viewer).Scan(&mine); err != nil {
			return fmt.Errorf("read caller reaction: %w", err)
		}
		summary.ReactedByCaller = mine == 1
	}
	return nil
}

// reactorPageTx reads one emoji's reactors by reaction time, ties by member.
func reactorPageTx(ctx context.Context, database queryer, filter ReactionFilter, sequence int64, cursor *reactionCursor) (ReactorPage, error) {
	query := `SELECT r.member_id, m.display_name, m.status, r.created_at_us
FROM message_reactions r JOIN members m ON m.member_id = r.member_id
WHERE r.message_id = ? AND r.emoji = ?`
	args := []any{filter.MessageID, filter.Emoji}
	if cursor != nil {
		query += ` AND (r.created_at_us > ? OR (r.created_at_us = ? AND r.member_id > ?))`
		args = append(args, cursor.At, cursor.At, cursor.Key)
	}
	query += ` ORDER BY r.created_at_us, r.member_id LIMIT ?`
	args = append(args, filter.Limit+1)
	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		return ReactorPage{}, fmt.Errorf("list reactors: %w", err)
	}
	page := ReactorPage{Sequence: sequence, Items: []Reactor{}}
	var at []int64
	for rows.Next() {
		var reactor Reactor
		var createdAt int64
		if err := rows.Scan(&reactor.MemberID, &reactor.DisplayName, &reactor.Membership, &createdAt); err != nil {
			rows.Close()
			return ReactorPage{}, fmt.Errorf("scan reactor: %w", err)
		}
		reactor.CreatedAt = fromUnixMicro(createdAt)
		page.Items = append(page.Items, reactor)
		at = append(at, createdAt)
	}
	if err := rows.Close(); err != nil {
		return ReactorPage{}, fmt.Errorf("list reactors: %w", err)
	}
	if len(page.Items) > filter.Limit {
		page.Items = page.Items[:filter.Limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeReactionCursor(reactionCursor{MessageID: filter.MessageID, Emoji: filter.Emoji,
			Sequence: sequence, At: at[filter.Limit-1], Key: last.MemberID})
	}
	return page, nil
}

// loadMessageReactions is the summary every message read carries: the first
// page of emoji summaries, how many emoji remain, and the cursor to them.
func loadMessageReactions(ctx context.Context, database queryer, messageID, viewer string) (MessageReactions, error) {
	sequence, err := reactionSequenceTx(ctx, database, messageID)
	if err != nil || sequence == 0 {
		return MessageReactions{Items: []ReactionSummary{}}, err
	}
	filter := ReactionFilter{MessageID: messageID, Limit: defaultHistoryLimit, Viewer: EventViewer{MemberID: viewer}}
	page, err := reactionSummaryPageTx(ctx, database, filter, sequence, nil)
	if err != nil {
		return MessageReactions{}, err
	}
	reactions := MessageReactions{Sequence: sequence, Items: page.Items, NextCursor: page.NextCursor}
	if page.NextCursor != "" {
		var total int64
		if err := database.QueryRowContext(ctx, `SELECT count(DISTINCT emoji) FROM message_reactions WHERE message_id = ?`,
			messageID).Scan(&total); err != nil {
			return MessageReactions{}, fmt.Errorf("count reaction emoji: %w", err)
		}
		reactions.MoreEmoji = total - int64(len(page.Items))
	}
	return reactions, nil
}

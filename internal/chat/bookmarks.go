package chat

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

const bookmarkUpdatedEvent = "message.bookmark.updated"

// AddBookmark keeps the original timestamp when a readable message is already
// bookmarked by this member.
func (r *Repository) AddBookmark(ctx context.Context, actor Actor, messageID string) (time.Time, error) {
	if actor.MemberID == "" {
		return time.Time{}, ErrForbidden
	}
	if identity.Validate(messageID, "msg") != nil {
		return time.Time{}, ErrNotFound
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	var at int64
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := readableMessage(ctx, tx, viewerFromActor(actor), messageID); err != nil {
			return err
		}
		now := r.now().UnixMicro()
		result, err := tx.ExecContext(ctx, `INSERT INTO message_bookmarks(member_id,message_id,bookmarked_at_us)
VALUES(?,?,?) ON CONFLICT(member_id,message_id) DO NOTHING`, actor.MemberID, messageID, now)
		if err != nil {
			return fmt.Errorf("insert bookmark: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 0 {
			at = now
			return r.appendBookmarkEvent(ctx, tx, actor, messageID)
		}
		return tx.QueryRowContext(ctx, `SELECT bookmarked_at_us FROM message_bookmarks
WHERE member_id=? AND message_id=?`, actor.MemberID, messageID).Scan(&at)
	})
	if err != nil {
		return time.Time{}, err
	}
	return fromUnixMicro(at), nil
}

// RemoveBookmark is also valid when the member can no longer read the message.
func (r *Repository) RemoveBookmark(ctx context.Context, actor Actor, messageID string) error {
	if actor.MemberID == "" {
		return ErrForbidden
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.withWrite(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM message_bookmarks WHERE member_id=? AND message_id=?", actor.MemberID, messageID)
		if err != nil {
			return fmt.Errorf("delete bookmark: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return err
		}
		return r.appendBookmarkEvent(ctx, tx, actor, messageID)
	})
}

func (r *Repository) appendBookmarkEvent(ctx context.Context, tx *sql.Tx, actor Actor, messageID string) error {
	sequence, err := r.appendEventSequence(ctx, tx, actor, bookmarkUpdatedEvent, "message", messageID, nil)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE durable_events SET target_member_id=? WHERE sequence=?", actor.MemberID, sequence)
	return err
}

func loadPageBookmarks(ctx context.Context, db queryer, viewer, ids string, byID map[string]*Message) error {
	if viewer == "" {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT message_id FROM message_bookmarks
WHERE member_id=? AND message_id IN `+pageIDs, viewer, ids)
	if err != nil {
		return fmt.Errorf("load message bookmarks: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan message bookmark: %w", err)
		}
		byID[id].Bookmarked = true
	}
	return closeRows(rows, "message bookmarks")
}

type Bookmark struct {
	BookmarkedAt time.Time
	Message      Message
}

type BookmarkPage struct {
	Bookmarks  []Bookmark
	NextBefore *string
}

type bookmarkPosition struct {
	atUS      int64
	messageID string
}

func (p bookmarkPosition) encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(p.atUS, 10) + ":" + p.messageID))
}

func decodeBookmarkPosition(before string) (bookmarkPosition, error) {
	invalid := fmt.Errorf("%w: before must be a bookmark cursor", ErrInvalidRequest)
	if len(before) > 256 {
		return bookmarkPosition{}, invalid
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(before)
	if err != nil {
		return bookmarkPosition{}, invalid
	}
	timestamp, messageID, _ := strings.Cut(string(raw), ":")
	atUS, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || identity.Validate(messageID, "msg") != nil {
		return bookmarkPosition{}, invalid
	}
	position := bookmarkPosition{atUS: atUS, messageID: messageID}
	if position.encode() != before {
		return bookmarkPosition{}, invalid
	}
	return position, nil
}

func (r *Repository) ListBookmarks(ctx context.Context, viewer EventViewer, before string, limit int) (BookmarkPage, error) {
	if viewer.MemberID == "" || viewer.Kind == ViewerService {
		return BookmarkPage{}, ErrForbidden
	}
	if limit < 1 || limit > 100 {
		return BookmarkPage{}, fmt.Errorf("%w: limit must be between 1 and 100", ErrInvalidRequest)
	}
	var position *bookmarkPosition
	if before != "" {
		decoded, err := decodeBookmarkPosition(before)
		if err != nil {
			return BookmarkPage{}, err
		}
		position = &decoded
	}

	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return BookmarkPage{}, err
	}
	defer tx.Rollback()

	query, args := bookmarkSelection(viewer, position)
	rows, err := tx.QueryContext(ctx, "SELECT b.bookmarked_at_us,b.message_id"+query+
		" ORDER BY b.bookmarked_at_us DESC,b.message_id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return BookmarkPage{}, fmt.Errorf("select bookmarks: %w", err)
	}
	positions := make([]bookmarkPosition, 0, limit)
	ids := make([]string, 0, limit)
	for rows.Next() {
		var p bookmarkPosition
		if err := rows.Scan(&p.atUS, &p.messageID); err != nil {
			rows.Close()
			return BookmarkPage{}, fmt.Errorf("scan bookmark: %w", err)
		}
		positions = append(positions, p)
		ids = append(ids, p.messageID)
	}
	if err := closeRows(rows, "bookmarks"); err != nil {
		return BookmarkPage{}, err
	}

	page := BookmarkPage{Bookmarks: make([]Bookmark, 0, len(ids))}
	if len(positions) == limit {
		last := positions[len(positions)-1]
		query, args := bookmarkSelection(viewer, &last)
		var more bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+query+")", args...).Scan(&more); err != nil {
			return BookmarkPage{}, fmt.Errorf("check for older bookmarks: %w", err)
		}
		if more {
			cursor := last.encode()
			page.NextBefore = &cursor
		}
	}
	messages, err := loadMessagesByID(ctx, tx, viewer.MemberID, ids, r.messageReadAfterEnvelope)
	if err != nil {
		return BookmarkPage{}, err
	}
	for i, message := range messages {
		page.Bookmarks = append(page.Bookmarks, Bookmark{BookmarkedAt: fromUnixMicro(positions[i].atUS), Message: message})
	}
	return page, tx.Commit()
}

func bookmarkSelection(viewer EventViewer, position *bookmarkPosition) (string, []any) {
	query := ` FROM message_bookmarks b INDEXED BY message_bookmarks_by_time
WHERE b.member_id=?`
	args := []any{viewer.MemberID}
	if position != nil {
		query += " AND (b.bookmarked_at_us,b.message_id)<(?,?)"
		args = append(args, position.atUS, position.messageID)
	}
	predicate, visibilityArgs := readableChannelSQL("c", viewer)
	query += ` AND EXISTS(SELECT 1 FROM messages m JOIN channels c ON c.channel_id=m.channel_id
WHERE m.message_id=b.message_id AND ` + predicate + ")"
	return query, append(args, visibilityArgs...)
}

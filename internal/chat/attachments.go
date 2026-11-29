package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/messagewire"
)

// Attachment is one file of a message. Its bytes live in the attachments
// directory under its ID; the row owns its state, and a removed attachment
// keeps its metadata.
type Attachment struct {
	ID        string
	FileName  string
	MediaType string
	SizeBytes int64
	SHA256    [sha256.Size]byte
	Removed   bool
}

// AttachmentEntry is an attachment with the message it belongs to, as the
// operator's file lists show it.
type AttachmentEntry struct {
	Attachment
	MessageID        string
	ChannelID        string
	SenderMemberID   string
	CreatedAt        time.Time
	AcceptedSequence int64
}

// StagedAttachment is one received file, hashed while it streamed. path is
// its incoming file; it is empty when the bytes were only compared with an
// earlier send's (an exact replay keeps nothing).
type StagedAttachment struct {
	FileName  string
	MediaType string
	SizeBytes int64
	SHA256    [sha256.Size]byte
	path      string
}

var (
	// ErrAttachmentRemoved: the operator removed this attachment's file.
	ErrAttachmentRemoved = errors.New("attachment was removed")
	// ErrAttachmentFileMissing: the row is current but its file is gone.
	ErrAttachmentFileMissing = errors.New("attachment file is missing")
)

const (
	attachmentsDirName   = "attachments"
	incomingPrefix       = ".incoming-"
	defaultMediaType     = "application/octet-stream"
	attachmentOrderSize  = "size"
	attachmentOrderNewer = "newest"
)

// AttachmentsDir is where attachment files live: beside the room database.
func (r *Repository) AttachmentsDir() string {
	return filepath.Join(filepath.Dir(r.store.Path()), attachmentsDirName)
}

func (r *Repository) attachmentPath(id string) string {
	return filepath.Join(r.AttachmentsDir(), id)
}

// AttachmentPath is the file of a current attachment, for local readers that
// open it themselves (agents read it with their own file tools).
func (r *Repository) AttachmentPath(id string) string { return r.attachmentPath(id) }

// ValidateAttachmentFileName accepts a display name of 1 to 255 UTF-8 bytes
// with no '/', NUL or control character; it is never used as a path.
func ValidateAttachmentFileName(name string) error {
	if name == "" || len(name) > messagewire.MaxAttachmentFileNameBytes || !utf8.ValidString(name) {
		return fmt.Errorf("%w: attachment file name must be 1 to %d bytes of UTF-8", ErrInvalidRequest, messagewire.MaxAttachmentFileNameBytes)
	}
	for _, r := range name {
		if r == '/' || unicode.IsControl(r) {
			return fmt.Errorf("%w: attachment file name must not contain '/' or control characters", ErrInvalidRequest)
		}
	}
	return nil
}

// NormalizeAttachmentMediaType returns the lowercase essence of a media type,
// without parameters; an empty value is application/octet-stream. The type
// and subtype are RFC 6838 restricted names.
func NormalizeAttachmentMediaType(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return defaultMediaType, nil
	}
	essence, _, err := mime.ParseMediaType(value)
	if err != nil {
		return "", fmt.Errorf("%w: attachment media type: %v", ErrInvalidRequest, err)
	}
	kind, subtype, ok := strings.Cut(essence, "/")
	if !ok || !restrictedName(kind) || !restrictedName(subtype) || len(essence) > messagewire.MaxAttachmentMediaTypeBytes {
		return "", fmt.Errorf("%w: attachment media type %q is not a type/subtype of restricted-name characters", ErrInvalidRequest, essence)
	}
	return essence, nil
}

func restrictedName(value string) bool {
	if value == "" || len(value) > 127 {
		return false
	}
	for index, r := range value {
		alnum := r >= 'a' && r <= 'z' || r >= '0' && r <= '9'
		if index == 0 && !alnum || index > 0 && !alnum && !strings.ContainsRune("!#$&-^_.+", r) {
			return false
		}
	}
	return true
}

// StageAttachment reads one file body through limit+1 bytes, hashing it. With
// keep it is written to a new incoming file and synced; without, the bytes
// are only hashed (an exact replay's comparison). over reports a body longer
// than limit; nothing is kept then.
func (r *Repository) StageAttachment(body io.Reader, fileName, mediaType string, limit int64, keep bool) (staged StagedAttachment, over bool, err error) {
	if err := ValidateAttachmentFileName(fileName); err != nil {
		return StagedAttachment{}, false, err
	}
	if mediaType, err = NormalizeAttachmentMediaType(mediaType); err != nil {
		return StagedAttachment{}, false, err
	}
	staged = StagedAttachment{FileName: fileName, MediaType: mediaType}
	digest := sha256.New()
	var sink io.Writer = digest
	var file *os.File
	if keep {
		if err := r.ensureAttachmentsDir(); err != nil {
			return StagedAttachment{}, false, err
		}
		if file, err = os.CreateTemp(r.AttachmentsDir(), incomingPrefix+"*"); err != nil {
			return StagedAttachment{}, false, fmt.Errorf("create incoming attachment: %w", err)
		}
		sink = io.MultiWriter(file, digest)
	}
	discard := func() {
		if file != nil {
			file.Close()
			os.Remove(file.Name())
		}
	}
	n, err := io.Copy(sink, io.LimitReader(body, limit+1))
	if err != nil {
		discard()
		return StagedAttachment{}, false, fmt.Errorf("read attachment: %w", err)
	}
	if n > limit {
		discard()
		return StagedAttachment{SizeBytes: n}, true, nil
	}
	staged.SizeBytes = n
	copy(staged.SHA256[:], digestSum(digest))
	if file != nil {
		if err := file.Sync(); err != nil {
			discard()
			return StagedAttachment{}, false, fmt.Errorf("sync incoming attachment: %w", err)
		}
		if err := file.Close(); err != nil {
			os.Remove(file.Name())
			return StagedAttachment{}, false, fmt.Errorf("close incoming attachment: %w", err)
		}
		staged.path = file.Name()
	}
	return staged, false, nil
}

func digestSum(digest hash.Hash) []byte { return digest.Sum(nil) }

// DiscardStaged removes incoming files that were not admitted.
func DiscardStaged(items []StagedAttachment) {
	for _, item := range items {
		if item.path != "" {
			os.Remove(item.path)
		}
	}
}

// MessageReplayAttachments returns the attachments of the message an earlier
// send with this key admitted, so a repeated send is compared with them
// rather than stored again. found is false for a new key. The send itself
// still decides replay by its full request digest.
func (r *Repository) MessageReplayAttachments(ctx context.Context, actor Actor, key string) ([]Attachment, bool, error) {
	if actor.MemberID == "" {
		return nil, false, nil
	}
	var messageID string
	err := r.store.DB().QueryRowContext(ctx, `SELECT result_message_id FROM idempotency_records
WHERE project_id = ? AND actor_scope = ? AND operation = 'message.create' AND idempotency_key = ?`,
		r.store.ProjectID(), "member:"+actor.MemberID, key).Scan(&messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read message idempotency: %w", err)
	}
	attachments, err := loadMessageAttachments(ctx, r.store.DB(), messageID)
	return attachments, err == nil, err
}

// admitAttachmentsTx moves staged files to their attachment names and records
// them. Each file is synced already; the directory is synced here, before
// the transaction commits, so a committed row always has a durable file.
// renamed collects the files moved, for removal if the transaction fails.
func (r *Repository) admitAttachmentsTx(ctx context.Context, tx *sql.Tx, messageID string, staged []StagedAttachment, renamed *[]string) error {
	if len(staged) == 0 {
		return nil
	}
	if count := int64(len(staged)); count > r.settings.Get().MaxMessageAttachments {
		return &ErrMessageTooLarge{Setting: "max_message_attachments", Limit: r.settings.Get().MaxMessageAttachments, Size: count}
	}
	for position, item := range staged {
		if item.SizeBytes > r.settings.Get().MaxAttachmentBytes {
			return &ErrMessageTooLarge{Setting: "max_attachment_bytes", Limit: r.settings.Get().MaxAttachmentBytes, Size: item.SizeBytes}
		}
		if item.path == "" {
			// Compared for a replay that is no longer one (its message was
			// deleted with its channel): the bytes were not kept.
			return fmt.Errorf("%w: the earlier send with this key no longer exists; send again with a new key", ErrIdempotencyConflict)
		}
		id, err := r.generateID("att")
		if err != nil {
			return err
		}
		target := r.attachmentPath(id)
		if err := os.Rename(item.path, target); err != nil {
			return fmt.Errorf("store attachment: %w", err)
		}
		*renamed = append(*renamed, target)
		if _, err := tx.ExecContext(ctx, `INSERT INTO message_attachments(
attachment_id, message_id, position, file_name, media_type, size_bytes, sha256, accepted_sequence)
VALUES(?, ?, ?, ?, ?, ?, ?, (SELECT accepted_sequence FROM messages WHERE message_id = ?))`, id, messageID, position, item.FileName, item.MediaType, item.SizeBytes, item.SHA256[:], messageID); err != nil {
			return fmt.Errorf("insert message attachment: %w", err)
		}
	}
	return syncDir(r.AttachmentsDir())
}

// ensureAttachmentsDir creates the attachments directory if needed and syncs
// its parent, so the directory entry is as durable as the files a committed
// row will name in it. It syncs on every staging: an existing directory does
// not prove that its creator's sync finished or succeeded, and one sync per
// upload costs little.
func (r *Repository) ensureAttachmentsDir() error {
	dir := r.AttachmentsDir()
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create attachments directory: %w", err)
	}
	return syncDir(filepath.Dir(dir))
}

func syncDir(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open attachments directory: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync attachments directory: %w", err)
	}
	return nil
}

func loadMessageAttachments(ctx context.Context, database queryer, messageID string) ([]Attachment, error) {
	rows, err := database.QueryContext(ctx, `SELECT attachment_id, file_name, media_type, size_bytes, sha256, removed_at_us IS NOT NULL
FROM message_attachments WHERE message_id = ? ORDER BY position`, messageID)
	if err != nil {
		return nil, fmt.Errorf("load message attachments: %w", err)
	}
	defer rows.Close()
	attachments := []Attachment{}
	for rows.Next() {
		var item Attachment
		var digest []byte
		if err := rows.Scan(&item.ID, &item.FileName, &item.MediaType, &item.SizeBytes, &digest, &item.Removed); err != nil {
			return nil, fmt.Errorf("scan message attachment: %w", err)
		}
		copy(item.SHA256[:], digest)
		attachments = append(attachments, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load message attachments: %w", err)
	}
	return attachments, nil
}

const attachmentEntrySelect = `SELECT a.attachment_id, a.file_name, a.media_type, a.size_bytes, a.sha256,
a.removed_at_us IS NOT NULL, m.message_id, m.channel_id, m.sender_member_id, m.created_at_us, m.accepted_sequence
FROM message_attachments a JOIN messages m ON m.message_id = a.message_id`

func scanAttachmentEntry(row rowScanner) (AttachmentEntry, error) {
	var entry AttachmentEntry
	var digest []byte
	var createdAt int64
	if err := row.Scan(&entry.ID, &entry.FileName, &entry.MediaType, &entry.SizeBytes, &digest, &entry.Removed,
		&entry.MessageID, &entry.ChannelID, &entry.SenderMemberID, &createdAt, &entry.AcceptedSequence); err != nil {
		return AttachmentEntry{}, err
	}
	copy(entry.SHA256[:], digest)
	entry.CreatedAt = fromUnixMicro(createdAt)
	return entry, nil
}

// GetAttachment returns one attachment and its message, removed or not.
func (r *Repository) GetAttachment(ctx context.Context, viewer EventViewer, id string) (AttachmentEntry, error) {
	if err := identity.Validate(id, "att"); err != nil {
		return AttachmentEntry{}, ErrNotFound
	}
	predicate, args := readableChannelSQL("c", viewer)
	args = append([]any{id}, args...)
	entry, err := scanAttachmentEntry(r.store.DB().QueryRowContext(ctx, attachmentEntrySelect+" WHERE a.attachment_id = ? AND EXISTS(SELECT 1 FROM channels c WHERE c.channel_id=m.channel_id AND "+predicate+")", args...))
	if errors.Is(err, sql.ErrNoRows) {
		return AttachmentEntry{}, ErrNotFound
	}
	if err != nil {
		return AttachmentEntry{}, fmt.Errorf("read attachment: %w", err)
	}
	return entry, nil
}

// OpenAttachment opens a current attachment's file for reading.
func (r *Repository) OpenAttachment(ctx context.Context, viewer EventViewer, id string) (AttachmentEntry, *os.File, error) {
	entry, err := r.GetAttachment(ctx, viewer, id)
	if err != nil {
		return AttachmentEntry{}, nil, err
	}
	if entry.Removed {
		return entry, nil, ErrAttachmentRemoved
	}
	file, err := os.Open(r.attachmentPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		// A removal may have unlinked it after the read above.
		if again, readErr := r.GetAttachment(ctx, viewer, id); readErr == nil && again.Removed {
			return again, nil, ErrAttachmentRemoved
		}
		return entry, nil, ErrAttachmentFileMissing
	}
	if err != nil {
		return entry, nil, fmt.Errorf("open attachment: %w", err)
	}
	return entry, file, nil
}

// RemoveAttachment marks an attachment removed and deletes its file after
// the transaction commits. Removal is final; repeating it returns the
// removed attachment without a new event. Operator only.
func (r *Repository) RemoveAttachment(ctx context.Context, actor Actor, id string) (AttachmentEntry, error) {
	if err := identity.Validate(id, "att"); err != nil {
		return AttachmentEntry{}, ErrNotFound
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return AttachmentEntry{}, err
	}
	var entry AttachmentEntry
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		var err error
		entry, err = scanAttachmentEntry(tx.QueryRowContext(ctx, attachmentEntrySelect+" WHERE a.attachment_id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read attachment: %w", err)
		}
		if err := readableMessage(ctx, tx, viewerFromActor(actor), entry.MessageID); err != nil {
			return err
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		if entry.Removed {
			return nil
		}
		// An operator session not attached to the human still removes as
		// the room's human, the only operator member.
		removedBy := actor.MemberID
		if removedBy == "" {
			if err := tx.QueryRowContext(ctx, "SELECT member_id FROM members WHERE kind = 'human' AND status = 'active'").Scan(&removedBy); err != nil {
				return fmt.Errorf("resolve removing member: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE message_attachments SET removed_at_us = ?, removed_by_member_id = ?
WHERE attachment_id = ?`, r.now().UnixMicro(), removedBy, id); err != nil {
			return fmt.Errorf("remove attachment: %w", err)
		}
		if err := r.appendEvent(ctx, tx, actor, "message.attachment_removed", "message", entry.MessageID, nil); err != nil {
			return err
		}
		if err := r.appendActivity(ctx, tx, actor, "attachment.remove", "attachment", id); err != nil {
			return err
		}
		entry.Removed = true
		r.pendingUnlinks = append(r.pendingUnlinks, r.attachmentPath(id))
		return nil
	})
	return entry, err
}

// AttachmentFilter selects the operator's file list.
type AttachmentFilter struct {
	Viewer    EventViewer
	Order     string
	ChannelID string
	Limit     int
	Cursor    string
	Offset    int
	// Query keeps files whose name contains it, ignoring case (Unicode simple
	// case folding). Empty keeps every file.
	Query string
}

// MaxAttachmentQueryChars bounds AttachmentFilter.Query, in characters.
const MaxAttachmentQueryChars = 200

const maxAttachmentOffset = 1_000_000

// AttachmentPage is one page of the file list. Totals cover every current
// row the filter selects, read with the page.
type AttachmentPage struct {
	Entries    []AttachmentEntry
	NextCursor string
	TotalBytes string
	TotalCount int64
}

type attachmentCursor struct {
	Order     string `json:"o"`
	ChannelID string `json:"c,omitempty"`
	Query     string `json:"q,omitempty"`
	Key       int64  `json:"k"`
	ID        string `json:"i"`
}

// ListAttachments pages current attachments by size or by message order,
// both descending with the attachment ID breaking ties. An offset counts
// from the start of the current result set. A cursor resumes from its last
// key. Each page and its totals are read in the same snapshot.
func (r *Repository) ListAttachments(ctx context.Context, filter AttachmentFilter) (AttachmentPage, error) {
	if filter.Order != attachmentOrderSize && filter.Order != attachmentOrderNewer {
		return AttachmentPage{}, fmt.Errorf("%w: order must be size or newest", ErrInvalidRequest)
	}
	if err := validateOptionalID(filter.ChannelID, "chn"); err != nil {
		return AttachmentPage{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if filter.Limit == 0 {
		filter.Limit = defaultHistoryLimit
	}
	if filter.Limit < 1 || filter.Limit > maxHistoryLimit {
		return AttachmentPage{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidRequest, maxHistoryLimit)
	}
	if filter.Offset < 0 || filter.Offset > maxAttachmentOffset {
		return AttachmentPage{}, fmt.Errorf("%w: offset must be between 0 and %d", ErrInvalidRequest, maxAttachmentOffset)
	}
	if filter.Offset != 0 && filter.Cursor != "" {
		return AttachmentPage{}, fmt.Errorf("%w: offset and cursor cannot be used together", ErrInvalidRequest)
	}
	if !utf8.ValidString(filter.Query) {
		return AttachmentPage{}, fmt.Errorf("%w: q must be valid UTF-8", ErrInvalidRequest)
	}
	if utf8.RuneCountInString(filter.Query) > MaxAttachmentQueryChars {
		return AttachmentPage{}, fmt.Errorf("%w: q must be at most %d characters", ErrInvalidRequest, MaxAttachmentQueryChars)
	}
	var cursor *attachmentCursor
	if filter.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(filter.Cursor)
		var value attachmentCursor
		if err != nil || json.Unmarshal(decoded, &value) != nil || identity.Validate(value.ID, "att") != nil {
			return AttachmentPage{}, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
		}
		if value.Order != filter.Order || value.ChannelID != filter.ChannelID || value.Query != filter.Query {
			return AttachmentPage{}, fmt.Errorf("%w: the cursor belongs to a different order, channel or q", ErrInvalidRequest)
		}
		cursor = &value
	}
	key, from := "a.size_bytes", "message_attachments a INDEXED BY message_attachments_by_size"
	if filter.Order == attachmentOrderNewer {
		key, from = "a.accepted_sequence", "message_attachments a INDEXED BY message_attachments_by_sequence"
	}
	predicate, args := readableChannelSQL("c", filter.Viewer)
	where := " WHERE a.removed_at_us IS NULL AND EXISTS(SELECT 1 FROM channels c WHERE c.channel_id=m.channel_id AND " + predicate + ")"
	if filter.ChannelID != "" {
		where += " AND m.channel_id = ?"
		args = append(args, filter.ChannelID)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AttachmentPage{}, fmt.Errorf("begin attachment list: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if filter.Query != "" {
		return listMatchingAttachments(ctx, tx, filter, cursor, key, from, where, args)
	}
	var page AttachmentPage
	var total int64
	if filter.ChannelID == "" {
		// Every current attachment from a covering index, less those in channels
		// the viewer can't read (only private mail channels, a handful of
		// channels): the total doesn't walk each attachment's message (R-14).
		var hiddenCount, hiddenBytes int64
		if err := tx.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM message_attachments INDEXED BY message_attachments_by_size WHERE removed_at_us IS NULL),
(SELECT coalesce(sum(size_bytes), 0) FROM message_attachments INDEXED BY message_attachments_by_size WHERE removed_at_us IS NULL)`).Scan(&page.TotalCount, &total); err != nil {
			return AttachmentPage{}, fmt.Errorf("total attachments: %w", err)
		}
		var err error
		if hiddenCount, hiddenBytes, err = unreadableAttachmentTotals(ctx, tx, filter.Viewer); err != nil {
			return AttachmentPage{}, fmt.Errorf("total attachments: %w", err)
		}
		page.TotalCount -= hiddenCount
		total -= hiddenBytes
	} else if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(a.size_bytes), 0)
FROM message_attachments a JOIN messages m ON m.message_id = a.message_id`+where, args...).Scan(&page.TotalCount, &total); err != nil {
		return AttachmentPage{}, fmt.Errorf("total attachments: %w", err)
	}
	page.TotalBytes = strconv.FormatInt(total, 10)
	query := strings.Replace(attachmentEntrySelect, "FROM message_attachments a", "FROM "+from, 1) + where
	if cursor != nil {
		query += " AND (" + key + " < ? OR (" + key + " = ? AND a.attachment_id < ?))"
		args = append(args, cursor.Key, cursor.Key, cursor.ID)
	}
	query += " ORDER BY " + key + " DESC, a.attachment_id DESC LIMIT ?"
	args = append(args, filter.Limit+1)
	if filter.Offset > 0 {
		query += " OFFSET ?"
		args = append(args, filter.Offset)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return AttachmentPage{}, fmt.Errorf("list attachments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		entry, err := scanAttachmentEntry(rows)
		if err != nil {
			return AttachmentPage{}, fmt.Errorf("scan attachment: %w", err)
		}
		page.Entries = append(page.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return AttachmentPage{}, fmt.Errorf("list attachments: %w", err)
	}
	if len(page.Entries) > filter.Limit {
		page.Entries = page.Entries[:filter.Limit]
		last := page.Entries[len(page.Entries)-1]
		next := attachmentCursor{Order: filter.Order, ChannelID: filter.ChannelID, Key: last.SizeBytes, ID: last.ID}
		if filter.Order == attachmentOrderNewer {
			next.Key = last.AcceptedSequence
		}
		encoded, _ := json.Marshal(next)
		page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
	}
	if page.Entries == nil {
		page.Entries = []AttachmentEntry{}
	}
	return page, nil
}

// foldName maps a string to its Unicode simple case folding, so two names
// that differ only in case fold to the same text.
func foldName(value string) string {
	return strings.Map(func(r rune) rune {
		folded := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < folded {
				folded = next
			}
		}
		return folded
	}, value)
}

// listMatchingAttachments serves a list with a name filter. SQLite folds only
// ASCII case, so the readable rows are read in order and matched here; the
// totals, the cursor and the page all see the same matches. The cost grows
// with the number of readable files: about 0.3 s per 10^5 files, well inside the 10^4 design target.
func listMatchingAttachments(ctx context.Context, tx *sql.Tx, filter AttachmentFilter, cursor *attachmentCursor, key, from, where string, args []any) (AttachmentPage, error) {
	query := strings.Replace(attachmentEntrySelect, "FROM message_attachments a", "FROM "+from, 1) + where +
		" ORDER BY " + key + " DESC, a.attachment_id DESC"
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return AttachmentPage{}, fmt.Errorf("list attachments: %w", err)
	}
	defer rows.Close()
	needle := foldName(filter.Query)
	page := AttachmentPage{Entries: []AttachmentEntry{}}
	var total int64
	more := false
	for rows.Next() {
		entry, err := scanAttachmentEntry(rows)
		if err != nil {
			return AttachmentPage{}, fmt.Errorf("scan attachment: %w", err)
		}
		if !strings.Contains(foldName(entry.FileName), needle) {
			continue
		}
		page.TotalCount++
		total += entry.SizeBytes
		if page.TotalCount <= int64(filter.Offset) {
			continue
		}
		entryKey := entry.SizeBytes
		if filter.Order == attachmentOrderNewer {
			entryKey = entry.AcceptedSequence
		}
		if cursor != nil && (entryKey > cursor.Key || (entryKey == cursor.Key && entry.ID >= cursor.ID)) {
			continue
		}
		if len(page.Entries) < filter.Limit {
			page.Entries = append(page.Entries, entry)
		} else {
			more = true
		}
	}
	if err := rows.Err(); err != nil {
		return AttachmentPage{}, fmt.Errorf("list attachments: %w", err)
	}
	page.TotalBytes = strconv.FormatInt(total, 10)
	if more {
		last := page.Entries[len(page.Entries)-1]
		next := attachmentCursor{Order: filter.Order, ChannelID: filter.ChannelID, Query: filter.Query, Key: last.SizeBytes, ID: last.ID}
		if filter.Order == attachmentOrderNewer {
			next.Key = last.AcceptedSequence
		}
		encoded, _ := json.Marshal(next)
		page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
	}
	return page, nil
}

// sweepAttachments makes the directory follow the table at startup: it
// removes incoming files, files without a row (a crash before commit, or a
// channel delete whose unlink did not finish) and files of removed rows (a
// removal whose unlink did not finish). It returns how many current rows
// have no file.
func (r *Repository) sweepAttachments(ctx context.Context) (int, error) {
	entries, err := os.ReadDir(r.AttachmentsDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("read attachments directory: %w", err)
	}
	// One read of the table; the folder is then compared against the set.
	rows, err := r.store.DB().QueryContext(ctx, `SELECT attachment_id, removed_at_us IS NOT NULL FROM message_attachments`)
	if err != nil {
		return 0, fmt.Errorf("check attachment files: %w", err)
	}
	defer rows.Close()
	removedRow := map[string]bool{}
	for rows.Next() {
		var id string
		var removed bool
		if err := rows.Scan(&id, &removed); err != nil {
			return 0, fmt.Errorf("check attachment files: %w", err)
		}
		removedRow[id] = removed
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("check attachment files: %w", err)
	}
	present := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case strings.HasPrefix(name, incomingPrefix):
			os.Remove(filepath.Join(r.AttachmentsDir(), name))
		case identity.Validate(name, "att") == nil:
			if removed, known := removedRow[name]; !known || removed {
				os.Remove(filepath.Join(r.AttachmentsDir(), name))
				continue
			}
			present[name] = true
		}
	}
	missing := 0
	for id, removed := range removedRow {
		if !removed && !present[id] {
			missing++
		}
	}
	return missing, nil
}

// MissingAttachmentFiles is how many current attachments had no file at
// startup, for the startup diagnostic.
func (r *Repository) MissingAttachmentFiles() int { return r.missingAttachmentFiles }

// SHA256Hex is the lowercase hex digest, as the wire carries it.
func (a Attachment) SHA256Hex() string { return hex.EncodeToString(a.SHA256[:]) }

package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

// isMultipartSend reports a send that carries files. A JSON send keeps its
// own route through createMessage unchanged.
func isMultipartSend(request *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	return err == nil && mediaType == "multipart/form-data"
}

// createMessageWithAttachments admits one message and its files from a
// multipart/form-data body: first a "message" part holding the JSON send
// body, then one or more "file" parts. Files stream to disk as they arrive;
// nothing buffers a whole file. An exact replay is decided before current
// limits apply: its files are compared with the earlier send's, not stored.
func (server *Server) createMessageWithAttachments(writer http.ResponseWriter, request *http.Request, actor chat.Actor, key string) {
	reader, err := request.MultipartReader()
	if err != nil {
		writeError(writer, invalidRequest(fmt.Errorf("invalid multipart body: %w", err)))
		return
	}
	// Raw parts: NextPart would decode a quoted-printable part and drop its
	// Content-Transfer-Encoding before plainPart could refuse it.
	part, err := reader.NextRawPart()
	if err != nil {
		writeError(writer, invalidRequest(errors.New("a multipart send starts with a message part")))
		return
	}
	// A filename on the message part means nothing; browsers add
	// filename="blob" when a FormData field is a Blob.
	if part.FormName() != "message" {
		writeError(writer, invalidRequest(errors.New("the first part must be the message part (name=\"message\")")))
		return
	}
	if err := plainPart(part); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var body messageCreateRequest
	if err := decodeStrictReader(part.Header.Get("Content-Type"), part, &body, messageRequestBodyBytes); err != nil {
		writeError(writer, invalidMessageBody(err))
		return
	}
	if bytes.Equal(bytes.TrimSpace(body.SelectorProvenance), []byte("null")) {
		body.SelectorProvenance = nil
	}
	batch, err := parseSendQuestionBatch(body.QuestionBatch)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	mentions, err := chat.ParseMentions(body.Mentions)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	earlier, replay, err := server.repository.MessageReplayAttachments(request.Context(), actor, key)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	limits := server.repository.Settings()
	var staged []chat.StagedAttachment
	fail := func(value apiError) {
		chat.DiscardStaged(staged)
		writeError(writer, value)
	}
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fail(invalidRequest(fmt.Errorf("invalid multipart body: %w", err)))
			return
		}
		name := partFileName(part)
		if part.FormName() != "file" || name == "" {
			fail(invalidRequest(errors.New("after the message part, every part must be a file part (name=\"file\" with a filename)")))
			return
		}
		if err := plainPart(part); err != nil {
			fail(invalidRequest(err))
			return
		}
		index := len(staged)
		limit, keep := limits.MaxAttachmentBytes, true
		if replay {
			// Compared with the earlier send's file at this position.
			if index >= len(earlier) {
				fail(mapError(chat.ErrIdempotencyConflict))
				return
			}
			limit, keep = earlier[index].SizeBytes, false
		} else if count := int64(index + 1); count > limits.MaxMessageAttachments {
			fail(mapError(&chat.ErrMessageTooLarge{Setting: "max_message_attachments", Limit: limits.MaxMessageAttachments, Size: count}))
			return
		}
		item, over, err := server.repository.StageAttachment(part, name, part.Header.Get("Content-Type"), limit, keep)
		if err != nil {
			fail(mapError(err))
			return
		}
		if over {
			if replay {
				fail(mapError(chat.ErrIdempotencyConflict))
			} else {
				fail(mapError(&chat.ErrMessageTooLarge{Setting: "max_attachment_bytes", Limit: limit, Size: item.SizeBytes}))
			}
			return
		}
		staged = append(staged, item)
	}
	if len(staged) == 0 {
		writeError(writer, invalidRequest(errors.New("a multipart send needs at least one file part; send JSON for a message without files")))
		return
	}
	// SendMessage owns the staged files from here and removes any it does
	// not admit.
	result, err := server.repository.SendMessage(request.Context(), actor, chat.SendMessageRequest{
		IdempotencyKey: key, ChannelID: body.ChannelID, RecipientIDs: body.RecipientMemberIDs,
		ContentFormat: body.Content.Format, ContentText: body.Content.Text,
		Priority: string(body.Priority), ReplyToMessageID: body.ReplyToMessageID,
		ReplyBy: body.ReplyBy, ReplyFromMemberIDs: body.ReplyFromMemberIDs, ReplyWithinMS: replyWithin(body.ReplyWithinMS),
		SelectorProvenance: body.SelectorProvenance, Attachments: staged, QuestionBatch: batch,
		Mentions: mentions,
	})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	writeJSON(writer, status, sendMessageDocument(result))
}

// partFileName is the filename parameter exactly as sent (RFC 2231 decoded),
// unlike multipart.Part.FileName, which keeps only its last path element.
func partFileName(part *multipart.Part) string {
	_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	return params["filename"]
}

func plainPart(part *multipart.Part) error {
	if part.Header.Get("Content-Transfer-Encoding") != "" {
		return errors.New("multipart parts must not set Content-Transfer-Encoding")
	}
	return nil
}

type attachmentDocument struct {
	ID        string `json:"id"`
	FileName  string `json:"file_name"`
	MediaType string `json:"media_type"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	Removed   bool   `json:"removed"`
}

type attachmentEntryDocument struct {
	attachmentDocument
	MessageID        string `json:"message_id"`
	ChannelID        string `json:"channel_id"`
	SenderMemberID   string `json:"sender_member_id"`
	CreatedAt        string `json:"created_at"`
	AcceptedSequence int64  `json:"accepted_sequence"`
}

func attachmentEntryToDocument(entry chat.AttachmentEntry) attachmentEntryDocument {
	return attachmentEntryDocument{
		attachmentDocument: attachmentDocument{ID: entry.ID, FileName: entry.FileName, MediaType: entry.MediaType,
			SizeBytes: entry.SizeBytes, SHA256: entry.SHA256Hex(), Removed: entry.Removed},
		MessageID: entry.MessageID, ChannelID: entry.ChannelID, SenderMemberID: entry.SenderMemberID,
		CreatedAt: entry.CreatedAt.UTC().Format(time.RFC3339Nano), AcceptedSequence: entry.AcceptedSequence,
	}
}

// inlineImageTypes are the images the Web UI shows in its popup.
var inlineImageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// attachmentResponseType applies the read policy, first match wins: listed
// images inline as themselves; plain text, or a .log or .txt name (browsers
// often send those without a type), inline as UTF-8 plain text; everything
// else, including HTML and SVG, downloads as its stored type. Every case
// keeps the original file name.
func attachmentResponseType(entry chat.AttachmentEntry) (contentType, disposition string) {
	lower := strings.ToLower(entry.FileName)
	switch {
	case inlineImageTypes[entry.MediaType]:
		return entry.MediaType, "inline"
	case entry.MediaType == "text/plain" || strings.HasSuffix(lower, ".log") || strings.HasSuffix(lower, ".txt"):
		return "text/plain; charset=utf-8", "inline"
	case entry.MediaType == "application/pdf" || strings.HasSuffix(lower, ".pdf"):
		return "application/pdf", "inline"
	default:
		return entry.MediaType, "attachment"
	}
}

func (server *Server) getAttachment(writer http.ResponseWriter, request *http.Request, caller session.Session, _ chat.Actor) {
	entry, file, err := server.repository.OpenAttachment(request.Context(), viewerFromSession(caller), request.PathValue("attachment_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	defer file.Close()
	contentType, disposition := attachmentResponseType(entry)
	header := writer.Header()
	header.Set("Content-Type", contentType)
	header.Set("Content-Disposition", disposition+"; filename*=UTF-8''"+url.PathEscape(entry.FileName))
	header.Set("ETag", `"`+entry.SHA256Hex()+`"`)
	header.Set("Cache-Control", "private")
	header.Set("X-Content-Type-Options", "nosniff")
	// ServeContent adds Content-Length, ranges and conditional requests; the
	// type set above is never sniffed.
	http.ServeContent(writer, request, "", time.Time{}, file)
}

func (server *Server) removeAttachment(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	entry, err := server.repository.RemoveAttachment(request.Context(), actor, request.PathValue("attachment_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"attachment": attachmentEntryToDocument(entry)})
}

func (server *Server) listAttachments(writer http.ResponseWriter, request *http.Request, caller session.Session, _ chat.Actor) {
	if caller.Role != session.RoleOperator {
		writeError(writer, mapError(chat.ErrForbidden))
		return
	}
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		writeError(writer, invalidRequest(errors.New("invalid query encoding")))
		return
	}
	if err := validateQuery(request, "order", "channel_id", "limit", "cursor", "offset", "q"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	filter := chat.AttachmentFilter{Viewer: viewerFromSession(caller), Order: query.Get("order"), ChannelID: query.Get("channel_id"), Cursor: query.Get("cursor"), Query: query.Get("q")}
	if query.Has("offset") {
		if query.Has("cursor") {
			writeError(writer, invalidRequest(errors.New("offset and cursor cannot be used together")))
			return
		}
		filter.Offset, err = strconv.Atoi(query.Get("offset"))
		if err != nil {
			writeError(writer, invalidRequest(errors.New("offset must be an integer")))
			return
		}
	}
	if value := query.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil {
			writeError(writer, invalidRequest(errors.New("limit must be an integer")))
			return
		}
		filter.Limit = limit
	}
	page, err := server.repository.ListAttachments(request.Context(), filter)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	entries := make([]attachmentEntryDocument, 0, len(page.Entries))
	for _, entry := range page.Entries {
		entries = append(entries, attachmentEntryToDocument(entry))
	}
	var next any
	if page.NextCursor != "" {
		next = page.NextCursor
	}
	writeJSON(writer, http.StatusOK, map[string]any{"attachments": entries, "next_cursor": next,
		"total_bytes": page.TotalBytes, "total_count": page.TotalCount})
}

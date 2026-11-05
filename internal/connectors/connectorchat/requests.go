package connectorchat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// HistoryQuery validates a connector history request and produces the stable
// core query string. Watermark is required only when neither explicit cursor
// is present, keeping snapshot acquisition in the caller's room session.
func HistoryQuery(input HistoryRequest, watermark *int64) (string, error) {
	// Check the original bytes: trimming first could advertise a query that
	// exceeds the GET transport's public limit.
	if len(input.Query) > 8192 || !utf8.ValidString(input.Query) {
		return "", errors.New("query must be valid UTF-8 and at most 8192 UTF-8 bytes")
	}
	if input.Query != "" && strings.TrimSpace(input.Query) == "" {
		return "", errors.New("query must contain searchable words")
	}
	if input.AfterSequence != nil && input.AtOrBeforeSequence != nil {
		return "", errors.New("after_sequence and at_or_before_sequence are mutually exclusive")
	}
	if (input.AfterSequence != nil && *input.AfterSequence < 0) ||
		(input.AtOrBeforeSequence != nil && *input.AtOrBeforeSequence < 0) {
		return "", errors.New("message sequence cannot be negative")
	}
	if input.Limit < 0 || input.Limit > 100 {
		return "", errors.New("limit must be between 1 and 100 when set")
	}
	query := url.Values{}
	if input.AfterSequence != nil {
		query.Set("after_sequence", strconv.FormatInt(*input.AfterSequence, 10))
	} else if input.AtOrBeforeSequence != nil {
		query.Set("at_or_before_sequence", strconv.FormatInt(*input.AtOrBeforeSequence, 10))
	} else {
		if watermark == nil || *watermark < 0 {
			return "", errors.New("Teamup snapshot omitted its durable watermark")
		}
		query.Set("at_or_before_sequence", strconv.FormatInt(*watermark, 10))
	}
	if input.Limit != 0 {
		query.Set("limit", strconv.Itoa(input.Limit))
	}
	for name, value := range map[string]string{
		"channel_id": input.ChannelID, "sender_member_id": input.SenderMemberID,
		"recipient_member_id": input.RecipientMemberID, "reply_to_message_id": input.ReplyToMessageID,
		"priority": input.Priority,
		"q":        input.Query,
	} {
		if value != "" {
			query.Set(name, value)
		}
	}
	return query.Encode(), nil
}

// ValidateSend checks the complete local send input before taking a room.
// Sending rechecks attachments so a later filesystem change is still refused.
func ValidateSend(input SendRequest) error {
	if _, _, err := EncodeSend(input); err != nil {
		return err
	}
	_, err := AttachmentFiles(input.AttachmentPaths)
	return err
}

func EncodeSend(input SendRequest) ([]byte, string, error) {
	if input.IdempotencyKey == "" || input.ChannelID == "" || len(input.RecipientMemberIDs) == 0 || input.Text == "" && len(input.AttachmentPaths) == 0 {
		return nil, "", errors.New("idempotency_key, channel_id, recipient_member_ids, and text (or attachment_paths) are required")
	}
	if !ValidIdempotencyKey(input.IdempotencyKey) {
		return nil, "", errors.New("idempotency_key must be 1-128 ASCII letters, digits, '.', '_', '~', or '-'")
	}
	// Markdown by default: agents write it, and the Web UI renders it
	// (owner, 2026-10-13); text/plain stays available on request.
	if input.Format == "" {
		input.Format = "text/markdown"
	}
	if input.Format != "text/plain" && input.Format != "text/markdown" {
		return nil, "", errors.New("format must be text/plain or text/markdown")
	}
	if input.Priority == "" {
		input.Priority = "normal"
	}
	request := map[string]any{
		"channel_id": input.ChannelID, "recipient_member_ids": input.RecipientMemberIDs,
		"priority": input.Priority, "content": map[string]string{"format": input.Format, "text": input.Text},
	}
	if input.ReplyToMessageID != "" {
		request["reply_to_message_id"] = input.ReplyToMessageID
	}
	if input.ReplyFromMemberIDs != nil {
		request["reply_from_member_ids"] = input.ReplyFromMemberIDs
	}
	if input.ReplyBy != nil {
		request["reply_by"] = input.ReplyBy
	}
	if input.ReplyWithinMS != nil {
		request["reply_within_ms"] = input.ReplyWithinMS
	}
	if input.QuestionBatch != nil {
		// The core validates the batch; only its presence is checked here.
		if len(input.QuestionBatch.Questions) == 0 {
			return nil, "", errors.New("question_batch needs at least one question")
		}
		request["question_batch"] = input.QuestionBatch
	}
	if len(input.Mentions) > 0 {
		spans, err := resolveMentions(input.Text, input.Mentions)
		if err != nil {
			return nil, "", err
		}
		request["mentions"] = spans
	}
	body, err := json.Marshal(request)
	return body, input.IdempotencyKey, err
}

func ValidIdempotencyKey(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' ||
			char >= '0' && char <= '9' || char == '.' || char == '_' || char == '~' || char == '-' {
			continue
		}
		return false
	}
	return true
}

// AttachmentFile is one file a send attaches, checked before sending.
type AttachmentFile struct {
	Path      string
	Name      string
	MediaType string
}

// AttachmentFiles checks attachment paths before anything is sent: each must
// be absolute and name an existing regular file. The file name is the path's
// last element; the media type comes from its extension, if known.
func AttachmentFiles(paths []string) ([]AttachmentFile, error) {
	files := make([]AttachmentFile, 0, len(paths))
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("attachment path %q must be absolute", path)
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("attachment %q: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("attachment %q is not a regular file", path)
		}
		files = append(files, AttachmentFile{Path: path, Name: filepath.Base(path), MediaType: mime.TypeByExtension(filepath.Ext(path))})
	}
	return files, nil
}

// WriteMultipartSend writes a send with files: the message part (the JSON
// body EncodeSend made), then each file as it is read from disk. The file
// name travels as RFC 2231 filename*, so any name arrives exactly.
func WriteMultipartSend(writer *multipart.Writer, message []byte, files []AttachmentFile) error {
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="message"`)
	header.Set("Content-Type", "application/json")
	part, err := writer.CreatePart(header)
	if err != nil {
		return err
	}
	if _, err := part.Write(message); err != nil {
		return err
	}
	for _, file := range files {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", `form-data; name="file"; filename*=UTF-8''`+url.PathEscape(file.Name))
		if file.MediaType != "" {
			header.Set("Content-Type", file.MediaType)
		}
		part, err := writer.CreatePart(header)
		if err != nil {
			return err
		}
		source, err := os.Open(file.Path)
		if err != nil {
			return fmt.Errorf("attachment %q: %w", file.Path, err)
		}
		_, err = io.Copy(part, source)
		source.Close()
		if err != nil {
			return fmt.Errorf("attachment %q: %w", file.Path, err)
		}
	}
	return writer.Close()
}

package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// legacySearchExcerpt (the per-message lookup AT-484 replaced) asks FTS5 to mark the matches in one message, removes
// exactly the markers it inserted, and cuts a piece of at most limit bytes
// around the first match. Mention spans are never cut in two (cutExcerpt).
// The file names are marked in the same read and reported as the files whose
// name matched.
func legacySearchExcerpt(ctx context.Context, database queryer, expression string, sequence int64, text string, mentions [][2]int, limit int, files []Attachment) (*SearchExcerpt, []SearchFile, error) {
	open, close, ok := searchMarkers(text)
	if !ok {
		return nil, nil, errors.New("no free search markers")
	}
	names := make([]string, 0, len(files))
	for _, file := range files {
		names = append(names, file.FileName)
	}
	fileOpen, fileClose, ok := searchMarkers(strings.Join(names, "\n"))
	if !ok {
		return nil, nil, errors.New("no free search markers")
	}
	var marked, markedNames sql.NullString
	err := database.QueryRowContext(ctx, `SELECT highlight(messages_fts, 0, ?, ?), highlight(messages_fts, 1, ?, ?) FROM messages_fts
WHERE messages_fts MATCH ? AND rowid = ?`, string(open), string(close), string(fileOpen), string(fileClose), expression, sequence).Scan(&marked, &markedNames)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("highlight search match: %w", err)
	}
	matchedFiles := searchFiles(markedNames.String, fileOpen, fileClose, files)
	// Ranges are exact only when highlight()'s output, without the markers,
	// is the message text itself. It can drop characters (around a NUL), and
	// then no alignment is certain: the excerpt keeps the original text from
	// its start, without ranges, rather than mark a wrong span.
	plain := []rune(text)
	stripped, ranges := markedSpans(marked.String, open, close)
	if string(stripped) != text {
		return cutExcerpt(plain, nil, mentions, limit), matchedFiles, nil
	}
	return cutExcerpt(plain, ranges, mentions, limit), matchedFiles, nil
}

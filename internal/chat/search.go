package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxSearchQueryBytes bounds q. Decision: derive it from the narrowest
// transport. Serves: the advertised limit is the one that applies.
// Evidence: the Web UI launcher accepts 32 KiB of request line and headers,
// and percent-encoding can triple a query. Alternatives: max_message_bytes
// (too long for a GET through the launcher). Cost: 8 KiB of query text.
const MaxSearchQueryBytes = 8 << 10

// SearchExcerpt is where a message matched: a piece of its text with the
// matched spans as half-open code-point ranges within Text.
type SearchExcerpt struct {
	Text   string
	Ranges [][2]int
	// TextStart is the excerpt's code-point offset into the message text.
	TextStart int
	CutBefore bool
	CutAfter  bool
}

type searchTerm struct {
	text   string
	prefix bool
}

// searchExpression turns a person's query into an FTS5 expression. Words
// must all match; "quoted words" are a phrase (an unclosed quote runs to the
// end); a trailing * outside quotes is a prefix. Every term is passed as a
// quoted FTS5 string, so no operator, column filter or parenthesis is ever
// interpreted. Terms with no letter or digit are dropped.
func searchExpression(q string) (string, error) {
	if len(q) > MaxSearchQueryBytes {
		return "", fmt.Errorf("%w: search text is longer than %d bytes", ErrInvalidRequest, MaxSearchQueryBytes)
	}
	if !utf8.ValidString(q) {
		return "", fmt.Errorf("%w: search text is not valid UTF-8", ErrInvalidRequest)
	}
	if strings.TrimSpace(q) == "" {
		return "", fmt.Errorf("%w: search text is empty", ErrInvalidRequest)
	}
	var terms []searchTerm
	var word strings.Builder
	flushWord := func() {
		text := word.String()
		word.Reset()
		prefix := false
		if trimmed := strings.TrimRight(text, "*"); trimmed != text {
			text, prefix = trimmed, true
		}
		terms = append(terms, searchTerm{text: text, prefix: prefix})
	}
	runes := []rune(q)
	for index := 0; index < len(runes); index++ {
		switch r := runes[index]; {
		case r == '"':
			if word.Len() > 0 {
				flushWord()
			}
			end := index + 1
			for end < len(runes) && runes[end] != '"' {
				end++
			}
			terms = append(terms, searchTerm{text: strings.ReplaceAll(string(runes[index+1:end]), "\x00", " ")})
			index = end
		case unicode.IsSpace(r) || r == 0:
			// NUL cannot travel inside an FTS5 string; it separates words.
			if word.Len() > 0 {
				flushWord()
			}
		default:
			word.WriteRune(r)
		}
	}
	if word.Len() > 0 {
		flushWord()
	}
	var parts []string
	for _, term := range terms {
		if !strings.ContainsFunc(term.text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			continue
		}
		part := `"` + strings.ReplaceAll(term.text, `"`, `""`) + `"`
		if term.prefix {
			part += "*"
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("%w: search text has no searchable words", ErrInvalidRequest)
	}
	return strings.Join(parts, " "), nil
}

// searchMarkers returns two scalar values absent from text, scanning from
// U+E000 upward. They always exist: a message is at most 1 MiB, so it holds
// at most 1,048,576 distinct code points, fewer than the 1,056,768 values
// from U+E000 to U+10FFFF.
func searchMarkers(text string) (rune, rune, bool) {
	present := map[rune]bool{}
	for _, r := range text {
		present[r] = true
	}
	var found []rune
	for r := rune(0xE000); r <= unicode.MaxRune && len(found) < 2; r++ {
		if !present[r] {
			found = append(found, r)
		}
	}
	if len(found) < 2 {
		return 0, 0, false
	}
	return found[0], found[1], true
}

// SearchFile is one file of a search result whose name matched: the
// attachment and the matched spans as half-open code-point ranges within its
// file name.
type SearchFile struct {
	AttachmentID string
	Ranges       [][2]int
}

// markedSpans removes from marked exactly the markers it holds and returns
// the remaining text with the spans they enclosed, as half-open code-point
// ranges within that text.
func markedSpans(marked string, open, close rune) ([]rune, [][2]int) {
	var stripped []rune
	var ranges [][2]int
	start := -1
	for _, r := range marked {
		switch r {
		case open:
			start = len(stripped)
		case close:
			if start >= 0 && len(stripped) > start {
				ranges = append(ranges, [2]int{start, len(stripped)})
			}
			start = -1
		default:
			stripped = append(stripped, r)
		}
	}
	return stripped, ranges
}

// searchFiles places the highlight spans of the file-name field (one name
// per line, in the order of files) on the files they fall in. A span that
// crosses a line feed is cut there, each name getting its own range. When the
// highlighted field is not the names themselves no alignment is certain, and
// no file is reported rather than a wrong span.
func searchFiles(marked string, open, close rune, files []Attachment) []SearchFile {
	names := make([]string, 0, len(files))
	for _, file := range files {
		names = append(names, file.FileName)
	}
	field, spans := markedSpans(marked, open, close)
	if string(field) != strings.Join(names, "\n") {
		return []SearchFile{}
	}
	result := []SearchFile{}
	lineStart, line := 0, 0
	lineEnd := func() int {
		end := lineStart
		for end < len(field) && field[end] != '\n' {
			end++
		}
		return end
	}
	end := lineEnd()
	ranges := [][2]int{}
	flush := func() {
		if len(ranges) > 0 {
			result = append(result, SearchFile{AttachmentID: files[line].ID, Ranges: ranges})
			ranges = [][2]int{}
		}
	}
	for _, span := range spans {
		from := span[0]
		for from < span[1] {
			for from > end {
				flush()
				line++
				lineStart = end + 1
				end = lineEnd()
			}
			to := min(span[1], end)
			if from < to {
				ranges = append(ranges, [2]int{from - lineStart, to - lineStart})
			}
			if span[1] <= end {
				break
			}
			from = end + 1
		}
	}
	flush()
	return result
}

// searchExcerpts asks FTS5 once to mark the matches of every message of a
// page, removes exactly the markers it inserted, and gives each message a
// piece of at most limit bytes around its first match (SearchExcerpt) and the
// files whose name matched (SearchFiles). Mention spans are never cut in two
// (cutExcerpt). The statement text doesn't depend on the page: each message
// brings its own markers, absent from its text and file names, in the JSON
// list the one statement reads. A message the search no longer matches keeps
// no excerpt.
func searchExcerpts(ctx context.Context, database queryer, expression string, messages []Message, limit int) error {
	type probe struct {
		Sequence  int64  `json:"s"`
		Open      string `json:"o"`
		Close     string `json:"c"`
		FileOpen  string `json:"fo"`
		FileClose string `json:"fc"`
	}
	type marks struct{ open, close, fileOpen, fileClose rune }
	if len(messages) == 0 {
		return nil
	}
	probes := make([]probe, 0, len(messages))
	bySequence := make(map[int64]marks, len(messages))
	index := make(map[int64]int, len(messages))
	for i, message := range messages {
		open, close, ok := searchMarkers(message.ContentText)
		if !ok {
			return errors.New("no free search markers")
		}
		names := make([]string, 0, len(message.Attachments))
		for _, file := range message.Attachments {
			names = append(names, file.FileName)
		}
		fileOpen, fileClose, ok := searchMarkers(strings.Join(names, "\n"))
		if !ok {
			return errors.New("no free search markers")
		}
		probes = append(probes, probe{message.AcceptedSequence, string(open), string(close), string(fileOpen), string(fileClose)})
		bySequence[message.AcceptedSequence] = marks{open, close, fileOpen, fileClose}
		index[message.AcceptedSequence] = i
	}
	encoded, err := json.Marshal(probes)
	if err != nil {
		return fmt.Errorf("encode search probes: %w", err)
	}
	rows, err := database.QueryContext(ctx, `SELECT messages_fts.rowid,
highlight(messages_fts, 0, json_extract(j.value, '$.o'), json_extract(j.value, '$.c')),
highlight(messages_fts, 1, json_extract(j.value, '$.fo'), json_extract(j.value, '$.fc'))
FROM json_each(?) j CROSS JOIN messages_fts ON messages_fts.rowid = json_extract(j.value, '$.s') AND messages_fts MATCH ?`,
		string(encoded), expression)
	if err != nil {
		return fmt.Errorf("highlight search matches: %w", err)
	}
	defer rows.Close()
	type marked struct{ text, names sql.NullString }
	found := make(map[int64]marked, len(messages))
	for rows.Next() {
		var sequence int64
		var m marked
		if err := rows.Scan(&sequence, &m.text, &m.names); err != nil {
			return fmt.Errorf("highlight search matches: %w", err)
		}
		found[sequence] = m
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("highlight search matches: %w", err)
	}
	for sequence, m := range found {
		message, mark := &messages[index[sequence]], bySequence[sequence]
		message.SearchFiles = searchFiles(m.names.String, mark.fileOpen, mark.fileClose, message.Attachments)
		// Ranges are exact only when highlight()'s output, without the markers,
		// is the message text itself. It can drop characters (around a NUL), and
		// then no alignment is certain: the excerpt keeps the original text from
		// its start, without ranges, rather than mark a wrong span.
		plain := []rune(message.ContentText)
		stripped, ranges := markedSpans(m.text.String, mark.open, mark.close)
		mentions := mentionRuneSpans(message.Mentions)
		if string(stripped) != message.ContentText {
			ranges = nil
		}
		message.SearchExcerpt = cutExcerpt(plain, ranges, mentions, limit)
	}
	return nil
}

// cutExcerpt keeps at most limit bytes of plain: at most a quarter of the
// budget before the first match, then the match and what follows, cut at
// code-point boundaries. Unused budget is not refilled with earlier text, so
// the excerpt stays on the match. Ranges are clipped to the piece.
//
// A cut never splits a mention span, so no part of an old name shows: each
// end shrinks to exclude a span it would split, and widens to include it
// only when the first match lies inside that span. That is the one case an
// excerpt exceeds limit, by at most the span.
func cutExcerpt(plain []rune, ranges [][2]int, mentions [][2]int, limit int) *SearchExcerpt {
	focus := 0
	if len(ranges) > 0 {
		focus = ranges[0][0]
	}
	// Up to a quarter of the budget goes before the first match.
	begin, used := focus, 0
	for begin > 0 && used+utf8.RuneLen(plain[begin-1]) <= limit/4 {
		begin--
		used += utf8.RuneLen(plain[begin])
	}
	// A cut lead starts at a word, not inside one.
	if begin > 0 {
		for start := begin; start < focus; start++ {
			if unicode.IsSpace(plain[start]) {
				begin = start + 1
				break
			}
		}
	}
	end, size := begin, 0
	for end < len(plain) && size+utf8.RuneLen(plain[end]) <= limit {
		size += utf8.RuneLen(plain[end])
		end++
	}
	for _, span := range mentions {
		if span[0] < begin && begin < span[1] {
			if focus < span[1] {
				begin = span[0]
			} else {
				begin = span[1]
			}
		}
		if span[0] < end && end < span[1] {
			if span[0] <= focus {
				end = span[1]
			} else {
				end = span[0]
			}
		}
	}
	excerpt := &SearchExcerpt{Text: string(plain[begin:end]), Ranges: [][2]int{}, TextStart: begin,
		CutBefore: begin > 0, CutAfter: end < len(plain)}
	for _, span := range ranges {
		from, to := max(span[0], begin), min(span[1], end)
		if from < to {
			excerpt.Ranges = append(excerpt.Ranges, [2]int{from - begin, to - begin})
		}
	}
	return excerpt
}

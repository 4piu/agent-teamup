package chat

import (
	"context"
	"database/sql"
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
	Text      string
	Ranges    [][2]int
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

// searchExcerpt asks FTS5 to mark the matches in one message, removes
// exactly the markers it inserted, and cuts a piece of at most limit bytes
// around the first match.
func searchExcerpt(ctx context.Context, database queryer, expression string, sequence int64, text string, limit int) (*SearchExcerpt, error) {
	open, close, ok := searchMarkers(text)
	if !ok {
		return nil, errors.New("no free search markers")
	}
	var marked sql.NullString
	err := database.QueryRowContext(ctx, `SELECT highlight(messages_fts, 0, ?, ?) FROM messages_fts
WHERE messages_fts MATCH ? AND rowid = ?`, string(open), string(close), expression, sequence).Scan(&marked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("highlight search match: %w", err)
	}
	// highlight() can drop characters (around a NUL, for one), so its output
	// is aligned against the original text, which it is a subsequence of:
	// each range starts at the original position of its first matched
	// character and ends after its last.
	plain := []rune(text)
	var ranges [][2]int
	position, start, opening := 0, -1, false
	for _, r := range marked.String {
		switch r {
		case open:
			opening = true
		case close:
			if start >= 0 && position > start {
				ranges = append(ranges, [2]int{start, position})
			}
			start, opening = -1, false
		default:
			for position < len(plain) && plain[position] != r {
				position++
			}
			if position == len(plain) {
				// Not a subsequence: report the text without ranges.
				return cutExcerpt(plain, nil, limit), nil
			}
			if opening {
				start, opening = position, false
			}
			position++
		}
	}
	return cutExcerpt(plain, ranges, limit), nil
}

// cutExcerpt keeps at most limit bytes of plain: at most a quarter of the
// budget before the first match, then the match and what follows, cut at
// code-point boundaries. Unused budget is not refilled with earlier text, so
// the excerpt stays on the match. Ranges are clipped to the piece.
func cutExcerpt(plain []rune, ranges [][2]int, limit int) *SearchExcerpt {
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
	excerpt := &SearchExcerpt{Text: string(plain[begin:end]), Ranges: [][2]int{}, CutBefore: begin > 0, CutAfter: end < len(plain)}
	for _, span := range ranges {
		from, to := max(span[0], begin), min(span[1], end)
		if from < to {
			excerpt.Ranges = append(excerpt.Ranges, [2]int{from - begin, to - begin})
		}
	}
	return excerpt
}

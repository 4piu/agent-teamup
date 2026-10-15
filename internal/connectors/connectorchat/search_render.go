package connectorchat

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// Decision: mark matched code-point ranges in the core's excerpt with plain
// text brackets, leaving whole-message reads untouched. Serves: agents can
// find a match beyond the opening excerpt and request its exact message ID.
// Evidence: search_excerpt uses code points, not Go bytes or JS UTF-16 units.
// Alternative: showing only the opening text hides the reason for a match.
// Cost: two visual characters per range, counted by the actual output sizer;
// brackets are presentation, not a delimiter protocol for parsing bodies.
//
// Mentions inside the excerpt show current names, as everywhere else: each
// span is substituted, and the highlight ranges move through the
// substitutions (mapExcerptRanges). The excerpt's text_start places the
// spans; the core never splits one.
func renderSearchBody(excerpt *renderSearchExcerpt, mentions []renderMention, p MailboxPresentation) (string, error) {
	if excerpt == nil || !utf8.ValidString(excerpt.Text) {
		return "", errors.New("Teamup search omitted a valid search_excerpt")
	}
	runes := []rune(excerpt.Text)
	ranges := make([][2]int, 0, len(excerpt.Ranges))
	prior := 0
	for _, match := range excerpt.Ranges {
		if len(match) != 2 || match[0] < prior || match[1] <= match[0] || match[1] > len(runes) {
			return "", errors.New("Teamup search returned invalid code-point ranges")
		}
		ranges = append(ranges, [2]int{match[0], match[1]})
		prior = match[1]
	}
	runes, spans, err := projectMentions(runes, excerpt.TextStart, mentions, p)
	if err != nil {
		return "", err
	}
	var body strings.Builder
	if excerpt.CutBefore {
		body.WriteString("…")
	}
	prior = 0
	for _, match := range mapExcerptRanges(ranges, spans) {
		body.WriteString(string(runes[prior:match[0]]))
		body.WriteString("⟦")
		body.WriteString(string(runes[match[0]:match[1]]))
		body.WriteString("⟧")
		prior = match[1]
	}
	body.WriteString(string(runes[prior:]))
	if excerpt.CutAfter {
		body.WriteString("…")
	}
	return body.String(), nil
}

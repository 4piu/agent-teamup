package connectorchat

import (
	"errors"
	"sort"
)

// renderMention is one annotated span of a message's text, in code points.
type renderMention struct {
	Start  int     `json:"start"`
	Length int     `json:"length"`
	Kind   string  `json:"kind"`
	ID     string  `json:"id"`
	Name   *string `json:"name"`
	State  string  `json:"state"`
}

// mentionLabel is the text a span renders as: @ or # and the target's
// current name, from the presentation snapshot or else the mention's own
// wire name. A deleted target keeps its stored span text.
func mentionLabel(mention renderMention, stored []rune, p MailboxPresentation) []rune {
	name := ""
	if mention.Kind == "member" {
		for _, member := range p.Members {
			if member.ID == mention.ID {
				name = member.DisplayName
				break
			}
		}
	} else if channel, known := p.ChannelNames[mention.ID]; known {
		name = channel
	}
	if name == "" && mention.Name != nil {
		name = *mention.Name
	}
	if name == "" || mention.State == "deleted" {
		return stored
	}
	sigil := "@"
	if mention.Kind == "channel" {
		sigil = "#"
	}
	return []rune(sigil + name)
}

// projectMentions rewrites each mention span lying wholly inside text, whose
// first code point is at offset start of the message text, to its label. It
// returns the rendered text and the spans as [start, end) pairs in the old
// and new coordinates. Text outside spans is untouched.
func projectMentions(text []rune, start int, mentions []renderMention, p MailboxPresentation) ([]rune, [][4]int, error) {
	ordered := append([]renderMention(nil), mentions...)
	sort.SliceStable(ordered, func(a, b int) bool { return ordered[a].Start < ordered[b].Start })
	var rendered []rune
	var spans [][4]int
	prior := 0
	for _, mention := range ordered {
		if mention.Length < 2 || mention.Start < 0 {
			return nil, nil, errors.New("Teamup returned invalid mention spans")
		}
		from, to := mention.Start-start, mention.Start-start+mention.Length
		if to <= 0 || from >= len(text) {
			continue // outside this piece of text
		}
		if from < 0 || to > len(text) {
			return nil, nil, errors.New("Teamup returned a mention split by its excerpt")
		}
		if from < prior {
			return nil, nil, errors.New("Teamup returned overlapping mention spans")
		}
		rendered = append(rendered, text[prior:from]...)
		label := mentionLabel(mention, text[from:to], p)
		spans = append(spans, [4]int{from, to, len(rendered), len(rendered) + len(label)})
		rendered = append(rendered, label...)
		prior = to
	}
	return append(rendered, text[prior:]...), spans, nil
}

// renderMentionText is a message body with every mention at its current name.
func renderMentionText(text string, mentions []renderMention, p MailboxPresentation) (string, error) {
	if len(mentions) == 0 {
		return text, nil
	}
	rendered, _, err := projectMentions([]rune(text), 0, mentions, p)
	return string(rendered), err
}

// mapExcerptRanges moves highlight ranges through the substitutions: each
// shifts by the length changes before it, a range touching a substituted
// span grows to cover the whole label, and overlapping or touching ranges
// merge.
func mapExcerptRanges(ranges [][2]int, spans [][4]int) [][2]int {
	position := func(old int) int {
		shift := 0
		for _, span := range spans {
			switch {
			case old >= span[1]:
				shift = span[3] - span[1]
			case old > span[0]:
				return span[2]
			}
		}
		return old + shift
	}
	mapped := make([][2]int, 0, len(ranges))
	for _, match := range ranges {
		from, to := position(match[0]), position(match[1])
		for _, span := range spans {
			if span[0] < match[1] && match[0] < span[1] {
				from, to = min(from, span[2]), max(to, span[3])
			}
		}
		mapped = append(mapped, [2]int{from, to})
	}
	sort.SliceStable(mapped, func(a, b int) bool { return mapped[a][0] < mapped[b][0] })
	merged := make([][2]int, 0, len(mapped))
	for _, match := range mapped {
		if last := len(merged) - 1; last >= 0 && match[0] <= merged[last][1] {
			merged[last][1] = max(merged[last][1], match[1])
			continue
		}
		merged = append(merged, match)
	}
	return merged
}

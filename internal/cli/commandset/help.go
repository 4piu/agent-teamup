package commandset

import (
	"strings"
	"unicode/utf8"
)

// WrapHelp wraps a command page at spaces while preserving existing line breaks
// and the indentation of usage examples and command lists.
func WrapHelp(page string) string {
	const columns = 80
	lines := strings.Split(page, "\n")
	for i, line := range lines {
		if utf8.RuneCountInString(line) <= columns {
			continue
		}
		content := strings.TrimLeft(line, " ")
		indent := line[:len(line)-len(content)]
		width := columns - len(indent)
		if width <= 0 {
			continue
		}
		var wrapped strings.Builder
		for utf8.RuneCountInString(content) > width {
			runes := []rune(content)
			end := strings.LastIndexByte(string(runes[:width+1]), ' ')
			if end <= 0 {
				break
			}
			wrapped.WriteString(indent + content[:end] + "\n")
			content = strings.TrimLeft(content[end:], " ")
		}
		wrapped.WriteString(indent + content)
		lines[i] = wrapped.String()
	}
	return strings.Join(lines, "\n")
}

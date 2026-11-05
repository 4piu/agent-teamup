package logrotate

import "strings"

// traceTextMax bounds one reason in a delivery trace line.
const traceTextMax = 160

// TraceText makes a reason from outside the trace's own code safe to write on
// one trace line (connector.md §5, host.md §8, T-3): it keeps plain words only,
// so no path, token, identifier or message text survives, replaces everything
// else with "…", and never spans lines.
func TraceText(reason string) string {
	var words []string
	for _, word := range strings.Fields(reason) {
		if plainWord(word) {
			words = append(words, word)
		} else if len(words) == 0 || words[len(words)-1] != "…" {
			words = append(words, "…")
		}
	}
	text := strings.Join(words, " ")
	if runes := []rune(text); len(runes) > traceTextMax {
		text = string(runes[:traceTextMax]) + "…"
	}
	return text
}

func plainWord(word string) bool {
	for _, r := range word {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || strings.ContainsRune(".,'’()-", r)) {
			return false
		}
	}
	return true
}

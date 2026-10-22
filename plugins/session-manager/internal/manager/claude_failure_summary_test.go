package manager

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// C-2: Claude's own failure text is kept as a bounded, single-line excerpt.
func TestClaudeFailureSummaryKeepsTheFirstLineOfClaudesText(t *testing.T) {
	const fixed = "Claude could not complete managed onboarding"
	if got := claudeFailureSummary("Failed to authenticate: OAuth session expired and could not be refreshed"); got != "Claude: Failed to authenticate: OAuth session expired and could not be refreshed" {
		t.Fatalf("summary = %q", got)
	}
	long := "first line\nsecond line " + strings.Repeat("x", 1000)
	if got := claudeFailureSummary(long); got != "Claude: first line" {
		t.Fatalf("multi-line = %q", got)
	}
	// One long line is cut at 200 bytes on a character boundary and stays valid UTF-8.
	wide := strings.Repeat("é", 300)
	got := claudeFailureSummary(wide)
	excerpt := strings.TrimPrefix(got, "Claude: ")
	if len(excerpt) > maxClaudeFailureExcerpt || !utf8.ValidString(got) || !strings.HasPrefix(wide, excerpt) || len(excerpt) < maxClaudeFailureExcerpt-1 {
		t.Fatalf("cut = %d bytes valid=%t", len(excerpt), utf8.ValidString(got))
	}
	// Control characters are removed; an empty excerpt keeps the fixed text.
	if got := claudeFailureSummary("\x1b[31mbad\x00 news\x07\r\nsecond"); got != "Claude: [31mbad news" {
		t.Fatalf("controls = %q", got)
	}
	// A blank or control-only first line keeps the fixed text, and never exposes a later line.
	for _, empty := range []string{"", "   ", "\n\nsecret second line", "\r\nsecret second line", "\x00\x01", "\x00\nsecret second line", "  \r\n second"} {
		if got := claudeFailureSummary(empty); got != fixed {
			t.Fatalf("%q = %q", empty, got)
		}
	}
	// CRLF ends the first line.
	if got := claudeFailureSummary("first\r\nsecond"); got != "Claude: first" {
		t.Fatalf("crlf = %q", got)
	}
	// Invalid UTF-8 never reaches the summary.
	if got := claudeFailureSummary("bad \xff\xfe bytes"); !utf8.ValidString(got) || got != "Claude: bad  bytes" {
		t.Fatalf("invalid utf-8 = %q", got)
	}
}

package adapter

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStderrTail(t *testing.T) {
	long := strings.Repeat("é", 5000) // 10000 bytes
	manyLines := ""
	for i := 0; i < 600; i++ {
		manyLines += strings.Repeat("x", 9) + string(rune('a'+i%26)) + "\n" // 10-byte lines
	}
	cases := []struct{ name, in, want string }{
		{"blank and white-space-only lines dropped", " \n\t \nfirst  \n   \nsecond\t\n", "first | second"},
		{"carriage returns", "a\r\nb\n\n", "a | b"},
		{"only blank lines", "\n  \n\t\r\n", ""},
		{"empty", "", ""},
		{"invalid bytes and escape", "bad \xff\xfe and \x1b[31mred", "bad \uFFFD\uFFFD and \uFFFD[31mred"},
		{"tab kept inside a line", "a\tb", "a\tb"},
	}
	for _, c := range cases {
		if got := StderrTail(c.in); got != c.want {
			t.Errorf("%s: StderrTail = %q, want %q", c.name, got, c.want)
		}
	}
	got := StderrTail(manyLines)
	if len(got) > StderrTailBytes {
		t.Errorf("many lines: len %d", len(got))
	}
	lines := strings.Split(got, " | ")
	if len(lines) < 300 || strings.Contains(got, "\n") {
		t.Errorf("many lines: kept %d lines", len(lines))
	}
	for _, line := range lines {
		if len(line) != 10 {
			t.Fatalf("many lines: partial line %q", line)
		}
	}
	// 4096 is exactly reached: the next whole line would not fit.
	if len(got)+3+10 <= StderrTailBytes {
		t.Errorf("many lines: dropped a line that fit (len %d)", len(got))
	}
	one := StderrTail(long)
	if len(one) > StderrTailBytes || !utf8.ValidString(one) || !strings.HasSuffix(long, one) || len(one) < StderrTailBytes-1 {
		t.Errorf("one long line: len %d valid %v", len(one), utf8.ValidString(one))
	}
}

func TestAppExitErrorText(t *testing.T) {
	with := &AppExitError{Status: "exit status 1", Stderr: "refused as root"}
	if got := with.Error(); got != "exit status 1: refused as root" {
		t.Errorf("with stderr: %q", got)
	}
	without := &AppExitError{Status: "signal: killed"}
	if got := without.Error(); got != "signal: killed, nothing on stderr" {
		t.Errorf("without stderr: %q", got)
	}
	inner := errors.New("inner")
	if !errors.Is(&AppExitError{Status: "exit status 1", Err: inner}, inner) {
		t.Error("Unwrap does not reach Err")
	}
	if got := NewAppExit(nil, "x\n", nil); got.Status != "exit status 0" || got.Stderr != "x" {
		t.Errorf("NewAppExit(nil) = %+v", got)
	}
}

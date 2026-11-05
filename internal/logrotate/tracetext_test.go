package logrotate

import "testing"

func TestTraceTextKeepsPlainWordsOnly(t *testing.T) {
	for in, want := range map[string]string{
		"Codex needs you.": "Codex needs you.",
		"provider error at /outside/project/private-transcript: token=PRIVATE_SENTINEL\nforged trace row": "provider error at … forged trace row",
		"failed 3 times": "failed … times",
		"":               "",
	} {
		if got := TraceText(in); got != want {
			t.Errorf("TraceText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := TraceText(string(make([]byte, 0)) + repeat("word ", 100)); len([]rune(got)) > traceTextMax+1 {
		t.Errorf("not bounded: %d", len([]rune(got)))
	}
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

package logrotate

import "testing"

func TestTraceTextWritesOnlyTeamupsOwnReasons(t *testing.T) {
	for in, want := range map[string]string{
		"Codex needs you.": "Codex needs you.",
		"Claude Code stopped before taking the message.":               "Claude Code stopped before taking the message.",
		"OpenCode restarted before taking the message.":                "OpenCode restarted before taking the message.",
		"provider rejected prompt Alice CANARYCONTENTBANANA":           TraceUnrecorded,
		"provider error at /outside/project: token=SECRET\nforged row": TraceUnrecorded,
		"Codex needs you.\nforged row":                                 TraceUnrecorded,
		"":                                                             TraceUnrecorded,
	} {
		if got := TraceText(in); got != want {
			t.Errorf("TraceText(%q) = %q, want %q", in, got, want)
		}
	}
}

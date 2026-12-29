package conversation

import "testing"

func TestConversationShowsClaudeCommandAndLocalReply(t *testing.T) {
	tests := []struct {
		row, kind, text string
	}{
		{`{"type":"user","message":{"content":"<command-name>/usage</command-name>\n<command-message>usage</command-message>\n<command-args></command-args>"}}`, "prompt", "/usage"},
		{`{"type":"user","message":{"content":[{"type":"text","text":"<command-message>custom</command-message>\n<command-name>/custom</command-name>\n<command-args>an argument</command-args>"}]}}`, "prompt", "/custom an argument"},
		{`{"type":"system","subtype":"local_command","content":"<local-command-stdout>line one\nline two</local-command-stdout>"}`, "reply", "line one\nline two"},
		{`{"type":"user","isMeta":true,"message":{"content":"<local-command-caveat>native output</local-command-caveat>"}}`, "", ""},
		{`{"type":"user","isMeta":true,"message":{"content":[{"type":"text","text":"The expanded custom command."}]}}`, "", ""},
		{`{"type":"assistant","message":{"content":[{"type":"text","text":"model reply"}]}}`, "reply", "model reply"},
	}
	for _, tc := range tests {
		items := parseRecord("claude", []byte(tc.row), 1)
		if tc.kind == "" {
			if len(items) != 0 {
				t.Fatalf("meta row was projected: %+v", items)
			}
			continue
		}
		if len(items) != 1 || items[0].Kind != tc.kind || items[0].Text != tc.text {
			t.Fatalf("%s: got %+v, want %s %q", tc.row, items, tc.kind, tc.text)
		}
	}
}

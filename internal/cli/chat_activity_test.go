package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestUnreportedActivityHumanOutputAndPrompt(t *testing.T) {
	for _, observed := range []any{nil, "2026-10-11T12:00:00Z"} {
		activity := map[string]any{"status": "unknown", "observed_at": observed, "historical": false}
		member := map[string]any{"id": "mem_worker", "display_name": "Worker", "kind": "agent", "presence": "online", "activity": activity}
		want := "activity=unknown"
		if observed == nil {
			want = "activity=Not reported yet"
		}
		var roster, prompt, wire bytes.Buffer
		if err := writeHumanMembers(&roster, []any{member}); err != nil {
			t.Fatal(err)
		}
		if _, err := promptChatChoice(bufio.NewReader(strings.NewReader("1\n")), &prompt, []map[string]any{member}, "Recipient", false); err != nil {
			t.Fatal(err)
		}
		for _, output := range []string{roster.String(), prompt.String()} {
			if !strings.Contains(output, want) {
				t.Fatalf("output = %q, want %q", output, want)
			}
		}
		if err := writeChatOutput(&wire, "members", map[string]any{"members": []any{member}}, true); err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(wire.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		got := decoded["members"].([]any)[0].(map[string]any)["activity"].(map[string]any)
		if got["status"] != "unknown" || got["observed_at"] != observed {
			t.Fatalf("JSON activity was relabelled: %#v", got)
		}
	}
}

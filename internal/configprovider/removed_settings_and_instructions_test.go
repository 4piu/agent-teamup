package configprovider

import (
	"fmt"
	"strings"
	"testing"
)

func TestRemovedSettingsRefused(t *testing.T) {
	for key, text := range map[string]string{
		"wake_retry_min_ms": "was removed; agents receive messages directly now; delete the key",
		"wake_retry_max_ms": "was removed; agents receive messages directly now; delete the key",
		"wake_inbox_bytes":  "was removed; agents receive the messages themselves now; delete the key",
		"amend_ms":          "was removed; nothing uses it any more; delete the key",
		"max_amendments":    "was removed; nothing uses it any more; delete the key",
		"wake_coalesce_ms":  "was removed; replaced by normal_delay_ms",
	} {
		t.Run(key, func(t *testing.T) {
			root := newRoot(t)
			put(t, root, settingsFile, fmt.Sprintf(`{"format_version":2,%q:1}`, key))
			_, problems := Check(root, nil)
			got := lines(problems)
			want := "settings.json: " + key + ": " + text
			if len(got) != 1 || got[0] != want {
				t.Fatalf("problems=%q; want %q", got, want)
			}
		})
	}
}

func TestBuiltInInstructions(t *testing.T) {
	lines := strings.Split(BuiltInRoomInstructions, "\n")
	if len(lines) != 14 {
		t.Fatalf("got %d lines, want 14 (intro and 13 rules)", len(lines))
	}
	if lines[0] != "A message can reach each agent you address and cost that agent a model turn. So:" {
		t.Errorf("first sentence = %q", lines[0])
	}
	for rule, want := range map[int]string{
		7:  "7. Wait for new mail to arrive; don't keep checking the inbox.",
		10: "10. If you have persistent memory for this room, save the newest revision of these rules there, replacing only this room's older copy.",
		11: "11. Answer every request addressed to you once, done or blocked, before you stop, as a reply to that request.",
		12: "12. When you need an answer by a certain time, set reply_by on the request.",
		13: "13. Send a decision question to the member who owns that decision, with related questions in the same message.",
	} {
		if got := lines[rule]; got != want {
			t.Errorf("rule %d = %q, want %q", rule, got, want)
		}
	}
}

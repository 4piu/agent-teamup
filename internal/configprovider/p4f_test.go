package configprovider

import (
	"fmt"
	"strings"
	"testing"
)

func TestP4fRemovedSettingsRefused(t *testing.T) {
	for key, text := range map[string]string{
		"wake_retry_min_ms": "was removed; agents receive messages directly now, so there is no wake to retry; delete the key",
		"wake_retry_max_ms": "was removed; agents receive messages directly now, so there is no wake to retry; delete the key",
		"wake_inbox_bytes":  "was removed; delivered messages replace the wake summary; delete the key",
		"amend_ms":          "was removed; there are no wake amendments any more; delete the key",
		"max_amendments":    "was removed; there are no wake amendments any more; delete the key",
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

func TestP4fBuiltInInstructions(t *testing.T) {
	lines := strings.Split(BuiltInRoomInstructions, "\n")
	if lines[0] != "A message can reach each agent you address and cost that agent a model turn. So:" {
		t.Errorf("first sentence = %q", lines[0])
	}
	if lines[7] != "7. Wait for new mail to arrive; don't keep checking the inbox." {
		t.Errorf("rule 7 = %q", lines[7])
	}
}

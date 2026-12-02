package commandset

import (
	"strings"
	"testing"
)

// AT-454: the public index names a plugin's persistent on/off Enable and Disable.
func TestAT454IndexSaysEnableAndDisable(t *testing.T) {
	for _, all := range []bool{false, true} {
		text := strings.Join(strings.Fields(Index(all, false)), " ")
		if !strings.Contains(text, "plugin Enable or disable plugins, and change their settings") {
			t.Fatalf("all=%t: plugin line missing in:\n%s", all, text)
		}
		for _, old := range []string{"Turn plugins", "on or off"} {
			if strings.Contains(text, old) {
				t.Fatalf("all=%t: old wording %q in:\n%s", all, old, text)
			}
		}
	}
}

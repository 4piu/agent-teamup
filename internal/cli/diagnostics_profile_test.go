package cli

import (
	"strings"
	"testing"
)

func TestDiagnosticsProfileRejectsInvalidArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		text string
	}{
		{nil, "KIND"},
		{[]string{"threadcreate"}, "kind"},
		{[]string{"heap", "--seconds", "1"}, "seconds"},
		{[]string{"cpu", "--seconds", "0"}, "seconds"},
		{[]string{"cpu", "--seconds", "121"}, "seconds"},
		{[]string{"cpu", "--seconds", "1.5"}, "seconds"},
		{[]string{"cpu", "--seconds"}, "seconds"},
		{[]string{"cpu", "--out", ""}, "out"},
		{[]string{"cpu", "--out", "one", "--out", "two"}, "out"},
		{[]string{"cpu", "--json", "extra"}, "extra"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			args := append([]string{"diagnostics", "profile"}, tc.args...)
			code, stdout, stderr := invoke(t, args, nil)
			if code != ExitFailure || stdout != "" || !strings.Contains(stderr, tc.text) {
				t.Fatalf("got %d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}

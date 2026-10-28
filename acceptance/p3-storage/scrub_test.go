//go:build acceptance

package p3storage

import (
	"os/exec"
	"strings"
	"testing"
)

// AT-216: a subprocess started by this package's tests must not see the
// harness variables of the app that launched the test run.
func TestSubprocessesDoNotInheritHostHarness(t *testing.T) {
	for _, name := range []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_PROJECT_DIR", "TMUX", "TMUX_PANE"} {
		out, err := exec.Command("sh", "-c", "printf %s \"${"+name+"-}\"").Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(out)); got != "" {
			t.Errorf("a subprocess inherited %s=%q from the host harness", name, got)
		}
	}
}

// Package testenv keeps test processes from inheriting live harness endpoints.
//
// Tests are often run from inside a coding harness. Its session identity and
// input endpoints are inherited by every subprocess a test starts, so a
// connector under test could deliver fixture input into that real
// conversation. Teamup never sets these variables for its own children, so
// removing them is safe for re-executed test helpers as well.
package testenv

import "os"

// HostHarnessVariables are the inherited native identity and input endpoints
// that a model-free test must never reach. A test needing one sets it
// explicitly for the subprocess it owns.
var HostHarnessVariables = []string{
	"CLAUDE_CODE_SESSION_ID",
	"CLAUDE_CODE_MESSAGING_SOCKET",
	"CLAUDE_CODE_MESSAGING_TOKEN",
	"CLAUDE_PROJECT_DIR",
	"TMUX",
	"TMUX_PANE",
}

// ScrubHostHarness removes HostHarnessVariables from the current process.
// Call it from TestMain before running tests that start subprocesses.
func ScrubHostHarness() {
	for _, name := range HostHarnessVariables {
		_ = os.Unsetenv(name)
	}
}

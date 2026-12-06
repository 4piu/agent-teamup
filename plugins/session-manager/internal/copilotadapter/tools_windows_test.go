package copilotadapter

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestWindowsToolStopSignalsEOFBeforeEndingTheJob(t *testing.T) {
	root := copilotToolsProject(t)
	marker := filepath.Join(root, "parent-exit-seen")
	t.Setenv("TEAMUP_TEST_COPILOT_EOF_MARKER", marker)
	a := &Adapter{Project: root}
	program, err := adapter.ManagedConnectorProgram(root)
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := a.startTools(t.Context(), adapter.Launch{}, "unit-test", program)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	child.stop()
	if elapsed := time.Since(started); elapsed < 5*time.Second || elapsed >= 8*time.Second {
		t.Fatalf("helper stopped after %s, want the 5-second grace", elapsed)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("helper never saw EOF: %v", err)
	}
}

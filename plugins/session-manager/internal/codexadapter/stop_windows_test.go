package codexadapter

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

func TestWindowsCodexStopEndsJobWithoutWaitingForGrace(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "frames.json"), []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_TEST_CODEX_ENVELOPE", "1")
	controller, err := codex.LaunchUnix(t.Context(), codex.LaunchOptions{
		Executable: exe, Directory: root, Args: []string{"app-server"}, CloseGrace: 4 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := controller.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed >= 4*time.Second {
		t.Fatalf("Codex stop waited %s for a server that kept running after WebSocket close", elapsed)
	}
}

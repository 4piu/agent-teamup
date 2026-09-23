package cursoracp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLiveCursorACPModelFreeHandshake(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CURSOR_ACP_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CURSOR_ACP_LIVE=1 for the pinned model-free Cursor ACP gate")
	}
	executable := os.Getenv("TEAMUP_CURSOR_BINARY")
	if executable == "" {
		executable = "cursor-agent"
	}
	resolved, err := exec.LookPath(executable)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		t.Fatal(err)
	}
	if found, lookErr := filepath.EvalSymlinks(resolved); lookErr == nil {
		resolved = found
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	observation, err := Probe(ctx, ProbeOptions{
		Executable: resolved, Directory: filepath.Clean(t.TempDir()), Environment: os.Environ(), Timeout: 15 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Cursor ACP observation: %+v", observation)
}

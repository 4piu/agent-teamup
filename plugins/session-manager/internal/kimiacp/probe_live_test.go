package kimiacp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLiveKimiACPModelFreeHandshake(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_KIMI_ACP_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_KIMI_ACP_LIVE=1 to run the exact model-free Kimi ACP gate")
	}
	executable := os.Getenv("TEAMUP_KIMI_BINARY")
	if executable == "" {
		executable = "kimi"
	}
	resolved, err := exec.LookPath(executable)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		t.Fatal(err)
	}
	if target, evaluateErr := filepath.EvalSymlinks(resolved); evaluateErr == nil {
		resolved = target
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	observation, err := Probe(ctx, ProbeOptions{Executable: resolved, Directory: filepath.Clean(t.TempDir()), Environment: os.Environ(), Timeout: 15 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Kimi observation: %+v", observation)
}

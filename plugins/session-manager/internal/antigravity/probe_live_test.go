package antigravity

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLiveAntigravityModelFreeSurface(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_ANTIGRAVITY_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_ANTIGRAVITY_LIVE=1 to run the exact model-free Antigravity gate")
	}
	executable := os.Getenv("TEAMUP_ANTIGRAVITY_BINARY")
	if executable == "" {
		executable = "agy"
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
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	observation, err := Probe(ctx, ProbeOptions{Executable: resolved, Directory: filepath.Clean(t.TempDir()), Environment: os.Environ(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Antigravity observation: %+v", observation)
}

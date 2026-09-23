package pirpc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLivePiRPCModelFreeHandshake(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_PI_RPC_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_PI_RPC_LIVE=1 to run the exact model-free Pi RPC gate")
	}
	executable := os.Getenv("TEAMUP_PI_BINARY")
	if executable == "" {
		executable = "pi"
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
	t.Logf("Pi observation: %+v", observation)
}

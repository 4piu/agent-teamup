package qwenacp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLiveQwenACPModelFreeHandshake(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_QWEN_ACP_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_QWEN_ACP_LIVE=1 to run the exact model-free Qwen ACP gate")
	}
	executable := os.Getenv("TEAMUP_QWEN_BINARY")
	if executable == "" {
		executable = "qwen"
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
	prefix := []string{}
	if entry := os.Getenv("TEAMUP_QWEN_ENTRY"); entry != "" {
		prefix = append(prefix, entry)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	observation, err := Probe(ctx, ProbeOptions{Executable: resolved, ArgumentPrefix: prefix, Directory: filepath.Clean(t.TempDir()), Environment: os.Environ(), Timeout: 15 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Qwen observation: %+v", observation)
}

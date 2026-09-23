package geminiacp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLiveGeminiACPModelFreeHandshake(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_GEMINI_ACP_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_GEMINI_ACP_LIVE=1 to run the exact model-free Gemini ACP gate")
	}
	executable := os.Getenv("TEAMUP_GEMINI_BINARY")
	if executable == "" {
		executable = "gemini"
	}
	resolved, err := exec.LookPath(executable)
	if err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		t.Fatal(err)
	}
	if found, lookErr := filepath.EvalSymlinks(absolute); lookErr == nil {
		absolute = found
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	observation, err := Probe(ctx, ProbeOptions{Executable: absolute, Directory: filepath.Clean(t.TempDir()), Environment: os.Environ(), Timeout: 15 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Version != PinnedVersion {
		t.Fatalf("observation = %#v", observation)
	}
}

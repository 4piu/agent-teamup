package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

func TestReviewB4VersionCheckHonorsCleanupDeadline(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "slow-codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n/bin/sleep 1\nprintf 'codex-cli 0.162.1\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	launches := 0
	runtime := &LocalCodexRuntime{launchStdio: func(ctx context.Context, _ codex.LaunchOptions) (*codex.Controller, error) {
		launches++
		return nil, ctx.Err()
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _ = runtime.ConnectDisposition(ctx, config.Profile{CodexBinary: binary, TeamupBinary: "/bin/true"}, dir, "")
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("cleanup deadline ignored by version subprocess: elapsed=%v, context=%v, controller launches=%d", elapsed, ctx.Err(), launches)
	}
}

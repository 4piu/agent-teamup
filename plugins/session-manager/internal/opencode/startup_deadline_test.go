//go:build linux || darwin

package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func TestLaunchStartupDeadlineStillReapsProcess(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "never-ready")
	const script = `#!/bin/sh
trap '' TERM
while :; do :; done
`
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	const startupLimit = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), startupLimit)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_, err := Launch(ctx, LaunchOptions{
		Executable: executable,
		Directory:  dir,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("launch = %v, want deadline exceeded", err)
	}
	if overrun := time.Since(deadline); overrun > 250*time.Millisecond {
		t.Errorf("launch waited %v after its startup deadline", overrun)
	}
	identity, ok := nativeprocess.FailedLaunchIdentity(err)
	if !ok {
		t.Fatal("launch failure lost the started process identity")
	}
	cleanupDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(cleanupDeadline) {
		absent, err := nativeprocess.LocalObserver().Absent(identity)
		if err != nil {
			t.Fatal(err)
		}
		if absent {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("OpenCode failed launch left native resources behind")
}

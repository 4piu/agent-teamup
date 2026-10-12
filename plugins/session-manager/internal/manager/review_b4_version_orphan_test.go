package manager

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReviewB4VersionParentExitLeavesNoChild(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "exiting-version-parent")
	pidFile := filepath.Join(dir, "child.pid")
	script := "#!/bin/sh\n/bin/sleep 30 &\nprintf '%s' $! > " + pidFile + "\nprintf 'codex-cli 0.162.1\\n'\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, versionErr := HarnessVersion(ctx, binary)
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("bad child pid %q: %v", data, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("version parent exited but stdout-holding child %d survived failed check: %v", pid, versionErr)
	}
}

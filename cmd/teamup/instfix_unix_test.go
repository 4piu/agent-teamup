//go:build !windows

package main

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

// A-3 (install.md §5.3 rule 5): SIGTERM during the source copy ends the run
// and removes its folder. The handler must already be installed then; without
// it the signal would kill the process and leave the folder behind.
func TestSigtermDuringTheSourceCopyRemovesTheRunFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	source := fixtureRepo(t, "package main\n\nfunc main() {}\n", 20000)
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for len(buildRuns(t, home)) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}()
	if err := installFrom(selected, fromOptions{source: source}); err == nil {
		t.Fatal("an interrupted install succeeded")
	}
	if runs := buildRuns(t, home); len(runs) != 0 {
		t.Fatalf("run folder left behind: %v", runs)
	}
}

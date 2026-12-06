package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

func TestWindowsInstallWaitsBeforeCreatingProjectDirectories(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	selected, err := project.Init(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lockDir, err := localruntime.PrepareProjectLocks(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := localruntime.AcquireLifecycleLock(t.Context(), filepath.Join(lockDir, "acquisition.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	started := make(chan error, 1)
	go func() {
		release, err := acquireProject(selected)
		if release != nil {
			release()
		}
		started <- err
	}()
	select {
	case err := <-started:
		t.Fatalf("install finished while acquisition lock was held: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	_, statErr := os.Stat(filepath.Join(selected.Root, ".teamup", "programs"))
	if err := os.Rename(filepath.Join(selected.Root, ".teamup"), filepath.Join(selected.Root, ".deleting")); err != nil {
		t.Fatal(err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-started:
		if err == nil {
			t.Fatal("install accepted a deleted project")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("install did not release its lock after deletion")
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("install touched project state before acquiring the lock: %v", statErr)
	}
}

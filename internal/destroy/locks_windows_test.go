package destroy

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	roomruntime "github.com/4piu/agent-teamup/internal/runtime"
	"golang.org/x/sys/windows"
)

func TestWindowsDeleteStagesStateAndSerializesStart(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	selected, err := project.Init(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lockDir, err := localruntime.PrepareProjectLocks(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Preview(ctx, selected.Root)
	if err != nil {
		t.Fatal(err)
	}
	lifecycleLock := filepath.Join(lockDir, "lifecycle.lock")
	toolchainLock, err := localruntime.AcquireLifecycleLock(ctx, filepath.Join(lockDir, "toolchain.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer toolchainLock.Release()

	deleted := make(chan error, 1)
	go func() { deleted <- Execute(ctx, plan) }()
	// Delete takes lifecycle before waiting on the toolchain lock held above.
	for {
		probe, err := localruntime.TryAcquireLifecycleLock(lifecycleLock)
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		probe.Release()
		select {
		case err := <-deleted:
			t.Fatalf("delete returned before taking lifecycle lock: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}

	started := make(chan error, 1)
	go func() {
		_, err := roomruntime.Up(ctx, selected.Root, false, nil)
		started <- err
	}()
	select {
	case err := <-started:
		t.Fatalf("start returned while delete held the lifecycle lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := toolchainLock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if err := <-started; err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("start after deletion = %v", err)
	}
	for _, path := range []string{filepath.Join(selected.Root, ".teamup"), tombstonePath(selected.Root, selected.Binding.ProjectID), lockDir} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("delete left %s: %v", path, err)
		}
	}
}

func listenTestEndpoint(projectID, endpoint string) (net.Listener, error) {
	return localruntime.ListenPipe(projectID, endpoint)
}

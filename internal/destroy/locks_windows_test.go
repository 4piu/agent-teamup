package destroy

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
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

func TestWindowsDeleteRefusesRunningWebUI(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	ctx := context.Background()
	room, err := project.Init(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lockDir, err := localruntime.PrepareProjectLocks(room.Root, room.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := localruntime.TryAcquireLifecycleLock(filepath.Join(lockDir, "webui-server.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	before, err := Preview(ctx, room.Root)
	if err != nil {
		t.Fatal(err)
	}
	err = ExecuteWithStop(ctx, before, func(context.Context) error {
		t.Error("attempted to stop the room while the Web UI was still running")
		return errors.New("unexpected room stop")
	})
	const want = "destroy: the Web UI is running for this project; stop it before destroying"
	if err == nil || err.Error() != want {
		t.Fatalf("delete = %v, want %q", err, want)
	}
	after, err := Preview(ctx, room.Root)
	if err != nil || !sameInventory(before, after) {
		t.Fatalf("refused delete changed the project: %v", err)
	}
	entries, err := os.ReadDir(lockDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "webui-server.lock" {
		t.Fatalf("refused delete changed the lock folder: %v, %v", entries, err)
	}
}

func TestWindowsDeleteRemovesWebUILocksAndReportsUnknownEntries(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		keepUnknown bool
	}{
		{"only project locks", false},
		{"unknown lock-folder entry", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Setenv("LOCALAPPDATA", t.TempDir())
			ctx := context.Background()
			room, err := project.Init(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			lockDir, err := localruntime.PrepareProjectLocks(room.Root, room.Binding.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			lockNames := []string{"webui-server.lock", "webui-config.lock"}
			for _, name := range lockNames {
				lock, err := localruntime.TryAcquireLifecycleLock(filepath.Join(lockDir, name))
				if err != nil {
					t.Fatal(err)
				}
				if err := lock.Release(); err != nil {
					t.Fatal(err)
				}
			}
			var retained []string
			if scenario.keepUnknown {
				unknown := filepath.Join(lockDir, "foreign.lock")
				if err := os.WriteFile(unknown, []byte("keep this"), 0o600); err != nil {
					t.Fatal(err)
				}
				retained = []string{unknown, lockDir}
			}
			plan, err := Preview(ctx, room.Root)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(plan.RetainedLocks, retained) {
				t.Fatalf("retained lock entries = %v, want %v", plan.RetainedLocks, retained)
			}
			if err := Execute(ctx, plan); err != nil {
				t.Fatal(err)
			}
			removed := []string{filepath.Join(room.Root, ".teamup")}
			for _, name := range lockNames {
				removed = append(removed, filepath.Join(lockDir, name))
			}
			if !scenario.keepUnknown {
				removed = append(removed, lockDir)
			}
			for _, path := range removed {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("delete left %s: %v", path, err)
				}
			}
			if scenario.keepUnknown {
				data, err := os.ReadFile(retained[0])
				if err != nil || string(data) != "keep this" {
					t.Fatalf("retained file = %q, %v", data, err)
				}
			}
		})
	}
}

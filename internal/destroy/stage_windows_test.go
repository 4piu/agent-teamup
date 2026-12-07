package destroy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"golang.org/x/sys/windows"
)

func TestWindowsDeleteRetriesBlockedStagingRename(t *testing.T) {
	const refusal = "destroy: a file under .teamup is in use; close the apps using this project and try again"
	for _, test := range []struct {
		name    string
		release bool
	}{
		{"file closes", true},
		{"file stays open", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("LOCALAPPDATA", t.TempDir())
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			root := testRoot(t)
			state := filepath.Join(root, ".teamup")
			path := filepath.Join(state, "config.json")
			writeTestFile(t, path, "preserve during staging")
			plan, err := Preview(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			tombstone := tombstonePath(root, plan.ProjectID)
			name, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			blocker := os.NewFile(uintptr(handle), path)
			defer blocker.Close()
			err = localruntime.RenameExclusive(state, tombstone)
			if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				t.Fatalf("open file did not block staging rename: %v", err)
			}
			if test.release {
				timer := time.AfterFunc(400*time.Millisecond, func() { _ = blocker.Close() })
				defer timer.Stop()
			}
			started := time.Now()
			err = Execute(ctx, plan)
			elapsed := time.Since(started)
			if test.release {
				if err != nil {
					t.Fatalf("delete did not retry until the file closed: %v", err)
				}
				if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("state remains after delete: %v", err)
				}
			} else {
				if err == nil || err.Error() != refusal || elapsed < 2*time.Second {
					t.Fatalf("delete = %v after %s, want the staging rename refusal after two seconds", err, elapsed)
				}
				after, err := Preview(ctx, root)
				if err != nil || !sameInventory(plan, after) {
					t.Fatalf("inventory changed after a blocked delete: %v", err)
				}
			}
			if _, err := os.Stat(tombstone); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staged state remains: %v", err)
			}
		})
	}
}

func TestWindowsStagingRetriesAtDeadline(t *testing.T) {
	root := testRoot(t)
	state := filepath.Join(root, ".teamup")
	path := filepath.Join(state, "config.json")
	writeTestFile(t, path, "held until after the 1.9-second attempt")
	tombstone := filepath.Join(root, "staged")
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	blocker := os.NewFile(uintptr(handle), path)
	defer blocker.Close()

	synctest.Test(t, func(t *testing.T) {
		go func() {
			time.Sleep(1950 * time.Millisecond)
			if err := blocker.Close(); err != nil {
				t.Error(err)
			}
		}()
		started := time.Now()
		if err := stageStateDirectory(t.Context(), state, tombstone); err != nil {
			t.Fatalf("staging at the deadline: %v", err)
		}
		if elapsed := time.Since(started); elapsed != 2*time.Second {
			t.Fatalf("staging finished after %s, want the 2-second attempt", elapsed)
		}
	})
	if _, err := os.Stat(filepath.Join(tombstone, "config.json")); err != nil {
		t.Fatalf("staged file: %v", err)
	}
}

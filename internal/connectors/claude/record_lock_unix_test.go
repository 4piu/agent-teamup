//go:build !windows

package claude

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSessionRecordLockFollowsLink(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "record.lock")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(directory, "linked.lock")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockSessionRecord(alias, true)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	second, err := lockSessionRecord(target, false)
	if err != nil {
		t.Fatal(err)
	}
	if second != nil {
		second()
		t.Fatal("another writer acquired the same record lock")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o644 {
		t.Fatalf("existing lock mode = %o, want 644", mode)
	}
}

//go:build !windows

package coreinstall

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSourceBinaryNeedsOnlyToBeAnExecutableFile(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "shared")
	if err := os.WriteFile(shared, []byte("x"), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o775); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(shared)
	if err != nil {
		t.Fatal(err)
	}
	if err := ownedExecutable(shared, info); err != nil {
		t.Fatalf("group-writable binary refused: %v", err)
	}

	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Lstat(plain)
	if err := ownedExecutable(plain, info); err == nil {
		t.Fatal("accepted a file that isn't executable")
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(shared, link); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Lstat(link)
	if err := ownedExecutable(link, info); err == nil {
		t.Fatal("accepted a symlink")
	}
}

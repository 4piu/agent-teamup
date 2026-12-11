//go:build !windows

package coreinstall

import (
	"os"
	"path/filepath"
	"strings"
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

func TestSourceBinaryLinkLeadsToTheProgram(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "program")
	if err := os.WriteFile(program, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(program, link); err != nil {
		t.Fatal(err)
	}
	got, err := followBinaryLink(link)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(program)
	if got != want {
		t.Fatalf("followed to %q, want %q", got, want)
	}
	info, err := os.Lstat(got)
	if err != nil || ownedExecutable(got, info) != nil {
		t.Fatalf("target refused: %v", err)
	}

	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, err := followBinaryLink(dangling); err == nil || !strings.Contains(err.Error(), "leads nowhere") {
		t.Fatalf("dangling link error = %v", err)
	}
}

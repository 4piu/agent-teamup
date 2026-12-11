//go:build !windows

package toolchain

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A pipe named where a file belongs is refused at once rather than waited on.
func TestSourceDigestDoesNotWaitOnAPipe(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(root, "data")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("pipes unavailable: %v", err)
	}
	done := make(chan error, 1)
	go func() { _, err := BundleDigestForInstall(root, "manifest.json"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a pipe was fingerprinted")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the digest waited on a pipe")
	}
}

//go:build !windows

package copilot

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func listenManagedMCPTestLink(t *testing.T) (string, net.Listener) {
	t.Helper()
	directory, err := os.MkdirTemp("", "cp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	path := filepath.Join(directory, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	return path, listener
}

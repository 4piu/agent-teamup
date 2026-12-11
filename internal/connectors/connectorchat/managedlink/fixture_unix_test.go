//go:build !windows

package managedlink

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func testLinkAddress(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "ml-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "link.sock")
}

func testInvalidLinkAddress() string { return "/var/tmp/../link.sock" }

func listenTestLink(path string) (net.Listener, error) {
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

func TestDialDriverThroughReadableDirectory(t *testing.T) {
	path := testLinkAddress(t)
	listener, err := listenTestLink(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	connection, err := dialDriver(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
}

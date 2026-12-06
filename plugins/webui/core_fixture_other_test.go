//go:build !windows

package webui

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func testCoreSocketPath(t *testing.T) string {
	t.Helper()
	// t.TempDir includes the test name, which can exceed the Unix socket path limit.
	directory, err := os.MkdirTemp("", "webui-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	return filepath.Join(directory, "core.sock")
}

func listenTestCore(address string) (net.Listener, error) {
	return net.Listen("unix", address)
}

func prepareTestProjectLocks(t *testing.T, _ string) { t.Helper() }

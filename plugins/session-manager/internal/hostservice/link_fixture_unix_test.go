//go:build !windows

package hostservice

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func testRoomEndpoint(_ *testing.T, project string) string {
	return filepath.Join(project, "room.sock")
}

func dialTestLink(_ *testing.T, path string) (net.Conn, error) { return net.Dial("unix", path) }

func checkTestLinkClosed(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("managed socket retained", err)
	}
}

func checkTestHostStore(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
}

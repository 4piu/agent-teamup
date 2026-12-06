//go:build !windows

package managedlink

import (
	"net"
	"os"
	"testing"
)

func testLinkPath(_ *testing.T, path string) string { return path }

func dialTestLink(_ *testing.T, path string) (net.Conn, error) { return net.Dial("unix", path) }

func checkTestLink(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
}

func checkTestLinkClosed(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("socket survived cleanup", err)
	}
}

func failTestLinkWrite(t *testing.T, session *session) {
	t.Helper()
	if err := session.conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
}

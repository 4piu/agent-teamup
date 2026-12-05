package antigravity

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDarwinHookAddress(t *testing.T) {
	output, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())
	address := HookAddress(os.Geteuid(), "prj_00000000000000000000000000", convA)
	want := filepath.Join(strings.TrimSpace(string(output)), "teamup-agy-4321740e642b1842.sock")
	if address != want || len(address) > 103 {
		t.Fatalf("address = %q (%d bytes), want %q within 103 bytes", address, len(address), want)
	}
}

func TestDarwinHookListenerStaleSocketAndPeer(t *testing.T) {
	dir, err := os.MkdirTemp("", "ag-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("stale socket missing: %v", err)
	}

	listener, err := listenHook(path, convA, os.Geteuid()+1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o", info.Mode().Perm())
	}
	if duplicate, err := bindHook(path); err == nil {
		duplicate.Close()
		t.Fatal("rebound a live socket")
	}

	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if uid, ok := peerUID(conn); !ok || uid != uint32(os.Geteuid()) {
		t.Fatalf("peer UID = %d, valid = %t", uid, ok)
	}
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, err := conn.Read(b[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("mismatched UID connection was not closed immediately: %v", err)
	}

	listener.Close()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present after close: %v", err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if replacement, err := bindHook(path); err == nil {
		replacement.Close()
		t.Fatal("replaced a regular file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Fatalf("regular file was modified: %q, %v", data, err)
	}
}

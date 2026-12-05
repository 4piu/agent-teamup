package managedlink

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDarwinSocketPathUsesWorkspaceHash(t *testing.T) {
	workspace := "/workspace/" + strings.Repeat("long-name/", 20) + "project"
	const roomSocket = "/private/tmp/room.sock"
	const want = "/private/tmp/teamup-link-ac9db60ec9b7f63e.sock"
	if path, err := SocketPath(workspace, roomSocket); err != nil || path != want {
		t.Fatalf("socket for long workspace = %q, %v; want %q", path, err, want)
	}
	if _, err := SocketPath(workspace, "/"+strings.Repeat("x", 71)+"/room.sock"); err == nil {
		t.Fatal("accepted a path over 103 bytes")
	}
}

func TestDarwinListenReplacesOnlyARefusedSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "link-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "link.sock")
	handle := func(context.Context, Frame) Frame { return Frame{} }

	original, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	original.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = original.Close() })
	if server, err := Listen(context.Background(), path, handle, nil); err == nil {
		_ = server.Close()
		t.Fatal("replaced a listening socket")
	}
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	server, err := Listen(context.Background(), path, handle, nil)
	if err != nil {
		t.Fatalf("could not replace the refused socket: %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })
	if info, err := os.Stat(path); err != nil || info.Mode() != os.ModeSocket|0o600 {
		t.Fatalf("replacement socket = %v, %v", info, err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket survives close: %v", err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if server, err := Listen(context.Background(), path, handle, nil); err == nil {
		_ = server.Close()
		t.Fatal("replaced a regular file")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "keep" {
		t.Fatalf("regular file = %q, %v", got, err)
	}
}

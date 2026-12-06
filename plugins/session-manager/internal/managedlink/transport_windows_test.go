package managedlink

import (
	"context"
	"io"
	"net"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

func testLinkPath(t *testing.T, _ string) string {
	t.Helper()
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	room, err := localruntime.Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	path, err := SocketPath("", room)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func dialTestLink(t *testing.T, path string) (net.Conn, error) {
	conn, _, err := localruntime.DialUserPipe(t.Context(), path)
	return conn, err
}

func checkTestLink(t *testing.T, path string) {
	t.Helper()
	listener, err := localruntime.ListenUserPipe(path)
	if err == nil {
		_ = listener.Close()
		t.Fatal("second listener acquired the managed link name")
	}
}

func checkTestLinkClosed(t *testing.T, path string) {
	t.Helper()
	listener, err := localruntime.ListenUserPipe(path)
	if err != nil {
		t.Fatal("managed link name survived cleanup", err)
	}
	_ = listener.Close()
}

func TestWindowsManagedLinkName(t *testing.T) {
	const id = "prj_00000000000000000000000000"
	sid, err := project.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	room, err := localruntime.Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	got, err := SocketPath(workspace, room)
	want := `\\.\pipe\teamup-v1-` + sid.String() + "-" + id + "-link"
	if err != nil || got != want {
		t.Fatalf("managed link = %q, %v; want %q", got, err, want)
	}
	if validLinkPath(room) {
		t.Fatal("accepted the room pipe as a managed link")
	}
	s, err := Listen(t.Context(), got, func(_ context.Context, _ Frame) Frame { return Frame{} }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	entries, err := os.ReadDir(workspace)
	if err != nil || len(entries) != 0 {
		t.Fatalf("pipe left files in the workspace: %v, %v", entries, err)
	}
}

// A Windows named pipe has no half-close. Fail the write while leaving
// the real reader waiting, so the server's write-failure path must close it.
type failedPipeWriter struct{ net.Conn }

func (failedPipeWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func failTestLinkWrite(t *testing.T, session *session) {
	t.Helper()
	session.writeMu.Lock()
	defer session.writeMu.Unlock()
	session.conn = failedPipeWriter{session.conn}
}

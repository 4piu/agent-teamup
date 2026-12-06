package hostservice

import (
	"net"
	"testing"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

func testRoomEndpoint(t *testing.T, _ string) string {
	t.Helper()
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := localruntime.Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return endpoint
}

func dialTestLink(t *testing.T, path string) (net.Conn, error) {
	conn, _, err := localruntime.DialUserPipe(t.Context(), path)
	return conn, err
}

func checkTestLinkClosed(t *testing.T, path string) {
	t.Helper()
	listener, err := localruntime.ListenUserPipe(path)
	if err != nil {
		t.Fatal("managed pipe retained", err)
	}
	_ = listener.Close()
}

func checkTestHostStore(t *testing.T, path string) {
	t.Helper()
	if err := project.CheckPrivatePath(path, false); err != nil {
		t.Fatal(err)
	}
}

package managedlink

import (
	"net"
	"testing"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
)

func testLinkAddress(t *testing.T) string {
	t.Helper()
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	room, err := localruntime.Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	path, err := localruntime.ManagedLinkPipeName(room)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func testInvalidLinkAddress() string { return `\\remote\pipe\teamup-v1-invalid-link` }

func listenTestLink(path string) (net.Listener, error) { return localruntime.ListenUserPipe(path) }

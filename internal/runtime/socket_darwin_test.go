package runtime

import (
	"errors"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
)

func TestDarwinSocketRefusesOtherFileAndReplacesStaleSocket(t *testing.T) {
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	path, err := localruntime.Endpoint(id, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	resolved := resolvedProject{paths: localruntime.Paths{SocketPath: path}}
	if err := reconcileUnpublishedSocket(t.Context(), resolved); err == nil || err.Error() != "local runtime: "+path+" exists and is not Teamup's socket" {
		t.Fatalf("non-socket refusal = %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep me" {
		t.Fatalf("non-socket file changed: %q, %v", data, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	listener, err := listenProjectSocket(id, path)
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
	if err := cleanupSocket(path); err == nil {
		t.Fatal("removed a listening socket")
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reconcileUnpublishedSocket(t.Context(), resolved); err != nil {
		t.Fatal(err)
	}
	replacement, err := listenProjectSocket(id, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clean stop left the socket: %v", err)
	}
}

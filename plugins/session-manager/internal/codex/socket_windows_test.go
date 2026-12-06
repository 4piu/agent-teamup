package codex

import (
	"net"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func TestWindowsCodexSocketDirectory(t *testing.T) {
	directory, socket, err := createUnixRuntimeDirectory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	if err := validatePrivateSocketDirectory(directory); err != nil {
		t.Fatal(err)
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := validatePrivateUnixSocket(socket); err != nil {
		t.Fatal(err)
	}

	user, err := project.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("O:S-1-5-21-1-2-3-1001D:P(A;OICI;FA;;;" + user.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	if err := validateSocketDirectoryAccess(descriptor, user); err == nil {
		t.Fatal("accepted a socket directory owned by another account")
	}
	if socketAccessIsPrivate(descriptor, user) {
		t.Fatal("accepted a socket file owned by another account")
	}
	administrator, err := windows.SecurityDescriptorFromString("O:BAD:P(A;;FA;;;" + user.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	if !socketAccessIsPrivate(administrator, user) {
		t.Fatal("refused a private socket file owned by Administrators")
	}
	if err := validateSocketDirectoryAccess(administrator, user); err == nil {
		t.Fatal("accepted a socket directory owned by Administrators")
	}

	shared, err := windows.SecurityDescriptorFromString("O:" + user.String() + "D:P(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	if socketAccessIsPrivate(shared, user) {
		t.Fatal("accepted a socket file that grants Everyone access")
	}
}

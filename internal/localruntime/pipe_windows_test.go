package localruntime

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func TestWindowsRoomPipe(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const helper = "TEAMUP_TEST_PIPE_HOLDER"
	if id := os.Getenv(helper); id != "" {
		address, err := Endpoint(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		listener, err := ListenPipe(id, address)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		fmt.Fprintln(os.Stdout, "ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	address, err := Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestWindowsRoomPipe$")
	child.Env = append(os.Environ(), helper+"="+id)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	var waited bool
	t.Cleanup(func() {
		_ = stdin.Close()
		if !waited {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	ready := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		ready <- scanner.Scan() && scanner.Text() == "ready"
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("pipe holder did not bind")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pipe holder did not report readiness")
	}
	other, err := ListenPipe(id, address)
	if other != nil {
		other.Close()
	}
	want := "local runtime: another process holds the room's pipe name " + address
	if err == nil || err.Error() != want {
		t.Fatalf("duplicate bind error = %v, want %q", err, want)
	}
	_ = stdin.Close()
	err = child.Wait()
	waited = true
	if err != nil {
		t.Fatal(err)
	}

	listener, err := ListenPipe(id, address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for i := 0; i < 2; i++ {
		peer, err := DialVerified(t.Context(), address)
		if err != nil {
			t.Fatal(err)
		}
		server, err := listener.Accept()
		if err != nil {
			peer.Close()
			t.Fatal(err)
		}
		_ = peer.Close()
		_ = server.Close()
	}
}

func TestWindowsPipeRefusesDifferentAccount(t *testing.T) {
	other, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	err = verifyPipeAccount(123, func(pid uint32) (*windows.SID, error) {
		if pid != 123 {
			t.Fatalf("searched PID %d", pid)
		}
		return other, nil
	})
	if err == nil {
		t.Fatal("peer with another SID was accepted")
	}
}

func TestWindowsExclusiveRenameKeepsExistingTarget(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	for name, value := range map[string]string{source: "source", target: "target"} {
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RenameExclusive(source, target); !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		t.Fatalf("exclusive rename error = %v", err)
	}
	for name, value := range map[string]string{source: "source", target: "target"} {
		got, err := os.ReadFile(name)
		if err != nil || string(got) != value {
			t.Fatalf("%s = %q, %v", name, got, err)
		}
	}
}

func TestWindowsPrivateFolderRejectsAnotherSID(t *testing.T) {
	root := t.TempDir()
	sid, err := project.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	unsafeDir := filepath.Join(root, "foreign-access")
	name, err := windows.UTF16PtrFromString(unsafeDir)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;;FA;;;" + sid.String() + ")(A;;GR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	if err := windows.CreateDirectory(name, &attributes); err != nil {
		t.Fatal(err)
	}
	want := "local runtime: " + unsafeDir + " must be private to you (owner you or Administrators; access only you, SYSTEM and Administrators)"
	if err := project.MakePrivateDirectory(unsafeDir); err == nil || err.Error() != want {
		t.Fatalf("private directory error = %v, want %q", err, want)
	}
	if err := project.MakePrivateDirectory(filepath.Join(root, "private")); err != nil {
		t.Fatal(err)
	}
}

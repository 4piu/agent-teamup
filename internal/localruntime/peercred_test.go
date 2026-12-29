//go:build linux

package localruntime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const crossUIDPeerSocketEnvironment = "TEAMUP_TEST_CROSS_UID_PEER_SOCKET"

func TestDialVerifiedAbstractEndpoint(t *testing.T) {
	address, err := AbstractEndpoint(testProjectID(t, 0x47), os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan error, 1)
	go func() {
		connection, err := listener.AcceptUnix()
		if err != nil {
			accepted <- err
			return
		}
		defer connection.Close()
		accepted <- VerifyAcceptedPeer(connection)
	}()
	connection, err := DialVerified(context.Background(), address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := <-accepted; err != nil {
		t.Fatal(err)
	}
	if _, err := DialVerified(context.Background(), "/tmp/pathname.sock"); err == nil {
		t.Fatal("pathname endpoint accepted")
	}
}

func TestVerifyPeerUID(t *testing.T) {
	if err := verifyPeerUID(1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := verifyPeerUID(1001, 1000); err == nil {
		t.Fatal("different peer UID accepted")
	}
}

func TestVerifyUnixPeerFailsClosedWhenCredentialsAreUnavailable(t *testing.T) {
	connection := &net.UnixConn{}
	if err := verifyUnixPeer(connection, 1000, func(*net.UnixConn) (*syscall.Ucred, error) {
		return nil, nil
	}); err == nil || !strings.Contains(err.Error(), "missing peer credentials") {
		t.Fatalf("missing credentials verification = %v", err)
	}
	if err := verifyUnixPeer(connection, 1000, func(*net.UnixConn) (*syscall.Ucred, error) {
		return nil, errors.New("unavailable")
	}); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("unavailable credentials verification = %v", err)
	}
	if err := verifyUnixPeer(connection, 1000, func(*net.UnixConn) (*syscall.Ucred, error) {
		return &syscall.Ucred{Uid: 1001}, nil
	}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("wrong credentials verification = %v", err)
	}
}

func TestVerifyAcceptedPeerRealUnixSocket(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "peer.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	result := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			result <- acceptErr
			return
		}
		defer connection.Close()
		if err := VerifyAcceptedPeer(connection); err != nil {
			result <- err
			return
		}
		want, err := IdentifyProcess(os.Getpid())
		if err != nil {
			result <- err
			return
		}
		if got := AcceptedPeerProcess(connection); got != want {
			result <- fmt.Errorf("accepted peer = %+v, want %+v", got, want)
			return
		}
		result <- nil
	}()
	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := VerifyDialedPeer(client); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out verifying peer credentials")
	}
	if os.Geteuid() < 0 {
		t.Fatal("invalid effective UID")
	}
}

func TestVerifyAcceptedPeerRejectsDifferentUIDRealUnixSocket(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("real different-UID peer test requires a privileged test launcher")
	}
	directory, err := os.MkdirTemp("/tmp", "teamup-cross-uid-peer-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(directory, "peer.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	// Relax the pathname mode only for this test so the kernel peer-credential
	// check, rather than filesystem denial, is the boundary under test.
	if err := os.Chmod(socketPath, 0o666); err != nil {
		t.Fatal(err)
	}
	verified := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			verified <- acceptErr
			return
		}
		defer connection.Close()
		verified <- VerifyAcceptedPeer(connection)
	}()

	command := exec.Command(os.Args[0], "-test.run=^TestCrossUIDPeerHelper$", "-test.count=1")
	command.Env = append(os.Environ(), crossUIDPeerSocketEnvironment+"="+socketPath)
	command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{
		Uid: 65534, Gid: 65534, NoSetGroups: true,
	}}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("different-UID helper: %v\n%s", err, output)
	}
	select {
	case err := <-verified:
		if err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("different-UID peer verification = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out rejecting different-UID peer")
	}
}

func TestCrossUIDPeerHelper(t *testing.T) {
	socketPath := os.Getenv(crossUIDPeerSocketEnvironment)
	if socketPath == "" {
		t.Skip("helper is launched only by the privileged cross-UID test")
	}
	connection, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if _, err := connection.Write([]byte("GET /health HTTP/1.0\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 1)
	if count, err := connection.Read(buffer); count != 0 || err == nil {
		t.Fatalf("rejected peer received response bytes: count=%d err=%v", count, err)
	}
}

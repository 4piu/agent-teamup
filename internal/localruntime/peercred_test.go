//go:build linux

package localruntime

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVerifyPeerUID(t *testing.T) {
	if err := verifyPeerUID(1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := verifyPeerUID(1001, 1000); err == nil {
		t.Fatal("different peer UID accepted")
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
		result <- VerifyAcceptedPeer(connection)
	}()
	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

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

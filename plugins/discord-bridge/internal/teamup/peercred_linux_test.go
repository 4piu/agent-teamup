//go:build linux

package teamup

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestVerifiedCoreDialChecksPeerUID(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "core.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	accepted := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			accepted <- acceptErr
			return
		}
		defer connection.Close()
		accepted <- nil
	}()
	connection, err := dialVerifiedCore(context.Background(), socketPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()
	if err := <-accepted; err != nil {
		t.Fatal(err)
	}

	noHTTP := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			noHTTP <- acceptErr
			return
		}
		defer connection.Close()
		_ = connection.SetReadDeadline(time.Now().Add(time.Second))
		buffer := make([]byte, 1)
		count, readErr := connection.Read(buffer)
		if count != 0 || !errors.Is(readErr, io.EOF) {
			noHTTP <- errors.New("rejected peer received application bytes or stayed open")
			return
		}
		noHTTP <- nil
	}()
	connection, err = dialCoreWithPeerCredentials(context.Background(), socketPath, func(*net.UnixConn) (*syscall.Ucred, error) {
		return &syscall.Ucred{Uid: uint32(os.Geteuid()) + 1}, nil
	})
	if connection != nil || err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched peer dial = %v, %v", connection, err)
	}
	if err := <-noHTTP; err != nil {
		t.Fatal(err)
	}
}

func TestCorePeerCredentialsFailClosed(t *testing.T) {
	connection := &net.UnixConn{}
	for _, test := range []struct {
		name string
		read corePeerCredentials
	}{
		{"missing reader", nil},
		{"missing credentials", func(*net.UnixConn) (*syscall.Ucred, error) { return nil, nil }},
		{"read error", func(*net.UnixConn) (*syscall.Ucred, error) { return nil, errors.New("unavailable") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := verifyCorePeer(connection, uint32(os.Geteuid()), test.read); err == nil {
				t.Fatal("unavailable peer credentials were accepted")
			}
		})
	}
}

//go:build linux

package localapi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

func TestCoreDialCancellationAndCredentialReadErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if connection, err := dialVerifiedCore(ctx, filepath.Join(t.TempDir(), "absent.sock")); connection != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled dial = %v, %v", connection, err)
	}
	sentinel := errors.New("credential read failed")
	if err := verifyCorePeer(&net.UnixConn{}, uint32(os.Geteuid()), func(*net.UnixConn) (*syscall.Ucred, error) {
		return nil, sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("credential error cause lost: %v", err)
	}
}

func TestMissingCredentialsCloseBeforeApplicationBytes(t *testing.T) {
	for _, test := range []struct {
		name string
		read corePeerCredentials
	}{
		{"missing reader", nil},
		{"missing credentials", func(*net.UnixConn) (*syscall.Ucred, error) { return nil, nil }},
		{"read error", func(*net.UnixConn) (*syscall.Ucred, error) { return nil, errors.New("unavailable") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "core.sock")
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if connection, err := dialCoreWithPeerCredentials(context.Background(), socket, test.read); connection != nil || err == nil {
				t.Fatalf("unverified dial = %v, %v", connection, err)
			}
			peer, err := listener.AcceptUnix()
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			_ = peer.SetReadDeadline(time.Now().Add(time.Second))
			var buffer [1]byte
			if count, err := peer.Read(buffer[:]); count != 0 || !errors.Is(err, io.EOF) {
				t.Fatalf("rejected connection count=%d error=%v", count, err)
			}
		})
	}
}

func TestHTTPTransportUsesVerifiedSocketWithoutConnectionReuse(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "core.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var connections atomic.Int32
	server := &http.Server{
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				connections.Add(1)
			}
		},
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			if request.Header.Get("Authorization") != "TeamupSession fixture" {
				t.Error("session header lost on actual transport")
			}
			writer.WriteHeader(http.StatusNoContent)
		}),
	}
	go server.Serve(listener)
	defer server.Close()
	client := NewHTTPClient(socket)
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 2 {
		request, err := NewRequest(ctx, "fixture", http.MethodGet, "/v1/test", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusNoContent {
			t.Errorf("HTTP status = %d", response.StatusCode)
		}
		response.Body.Close()
	}
	if count := connections.Load(); count != 2 {
		t.Fatalf("connections = %d; requests reused a connection", count)
	}
}

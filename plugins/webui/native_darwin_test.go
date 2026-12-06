package webui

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

func listenForDarwinPeer(t *testing.T) *net.UnixListener {
	t.Helper()
	address := testCoreSocketPath(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func TestDarwinCorePeer(t *testing.T) {
	listener := listenForDarwinPeer(t)
	connection, err := dialVerifiedCore(context.Background(), listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	connection.Close()
}

func TestDarwinCorePeerRejectsWrongUID(t *testing.T) {
	listener := listenForDarwinPeer(t)
	connection, err := dialCoreWithPeerUID(context.Background(), listener.Addr().String(), func(*net.UnixConn) (uint32, error) {
		return uint32(os.Geteuid()) + 1, nil
	})
	if connection != nil {
		connection.Close()
		t.Fatal("dial returned a connection to the mismatched peer")
	}
	if err == nil || !strings.Contains(err.Error(), "does not match effective UID") {
		t.Fatalf("dial with the wrong uid = %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	if err := listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	peer, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if err := peer.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if n, err := peer.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("rejected connection read = %d, %v, want EOF without data", n, err)
	}
}

func TestDarwinFlock(t *testing.T) {
	directory := t.TempDir()
	release, err := acquireServerLock(directory, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if second, err := acquireServerLock(directory, ""); !errors.Is(err, errServerRunning) {
		if second != nil {
			second()
		}
		t.Fatalf("second launcher lock = %v, want %v", err, errServerRunning)
	}
}

func TestDarwinConfigDirectoryFlock(t *testing.T) {
	directory := t.TempDir()
	release, err := lockDirectory(directory, "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	file, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("second config directory lock = %v, want %v", err, syscall.EWOULDBLOCK)
	}
}

func TestDarwinBrowserOpener(t *testing.T) {
	directory := t.TempDir()
	capture := filepath.Join(directory, "called")
	t.Setenv("PATH", directory)
	t.Setenv("TEAMUP_WEBUI_NO_BROWSER", "")
	t.Setenv("TEAMUP_TEST_BROWSER_CAPTURE", capture)
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$TEAMUP_TEST_BROWSER_CAPTURE\"\n"
	if err := os.WriteFile(filepath.Join(directory, "open"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	const target = "http://127.0.0.1:7310/path?x=1&y=2"
	if err := openBrowser(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSuffix(string(got), "\n") != target {
		t.Fatalf("browser arguments = %q, want %q", got, target)
	}
	if err := os.Remove(capture); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_WEBUI_NO_BROWSER", "1")
	if err := openBrowser(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(capture); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("browser invoked with NO_BROWSER=1 (stat = %v)", err)
	}
}

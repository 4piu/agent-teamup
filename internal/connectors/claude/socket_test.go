//go:build linux || darwin

package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testSocketDirectory(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestSocketSubmitterWritesAuthenticatedNativeMessage(t *testing.T) {
	path := filepath.Join(testSocketDirectory(t), "claude.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	values := map[string]string{
		claudeMessagingSocketEnvironment: "uds:" + path,
		claudeMessagingTokenEnvironment:  "private-test-token",
	}
	submitter, err := NewSocketSubmitterFromEnvironment(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	type frames struct {
		auth    map[string]any
		message map[string]any
		err     error
	}
	received := make(chan frames, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			received <- frames{err: acceptErr}
			return
		}
		defer connection.Close()
		scanner := bufio.NewScanner(connection)
		var result frames
		if !scanner.Scan() {
			result.err = scanner.Err()
			received <- result
			return
		}
		result.err = json.Unmarshal(scanner.Bytes(), &result.auth)
		if result.err == nil && scanner.Scan() {
			result.err = json.Unmarshal(scanner.Bytes(), &result.message)
		} else if result.err == nil {
			result.err = scanner.Err()
		}
		received <- result
	}()
	if err = submitter.Submit(context.Background(), "exact native prompt"); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-received:
		message, _ := result.message["message"].(map[string]any)
		if result.err != nil || result.auth["type"] != "auth" || result.auth["token"] != "private-test-token" ||
			result.message["type"] != "user" || message["role"] != "user" || message["content"] != "exact native prompt" {
			t.Fatalf("frames auth=%#v message=%#v err=%v", result.auth, result.message, result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("native socket frames were not received")
	}
}

func TestSocketSubmitterFailsClosedWhenEndpointChanges(t *testing.T) {
	directory := testSocketDirectory(t)
	path := filepath.Join(directory, "claude.sock")
	first, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	first.SetUnlinkOnClose(false)
	values := map[string]string{
		claudeMessagingSocketEnvironment: path,
		claudeMessagingTokenEnvironment:  "private-test-token",
	}
	submitter, err := NewSocketSubmitterFromEnvironment(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	// Keep the old inode allocated so replacement is deterministic on filesystems
	// which may immediately reuse a just-unlinked socket's inode.
	if err = os.Rename(path, path+".retired"); err != nil {
		t.Fatal(err)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	err = submitter.Submit(context.Background(), "must not reach replacement")
	var failure *DriverError
	if !errors.As(err, &failure) || !failure.DefiniteNoEffect || failure.OutcomeUnknown {
		t.Fatalf("replacement error = %#v", err)
	}
}

func TestSocketSubmitterRejectsMissingOrNonSocketEnvironment(t *testing.T) {
	regular := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, values := range map[string]map[string]string{
		"missing":      {},
		"relative":     {claudeMessagingSocketEnvironment: "relative.sock", claudeMessagingTokenEnvironment: "token"},
		"no token":     {claudeMessagingSocketEnvironment: regular},
		"regular file": {claudeMessagingSocketEnvironment: regular, claudeMessagingTokenEnvironment: "token"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewSocketSubmitterFromEnvironment(func(key string) string { return values[key] }); err == nil {
				t.Fatal("invalid native socket environment was accepted")
			}
		})
	}
}

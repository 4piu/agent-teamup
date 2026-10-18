package claudedriver

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

func TestPrivateServerRoundTripAndReplay(t *testing.T) {
	request := testRequest(t)
	control := &fakeController{receipt: claude.Receipt{MessageID: request.CommandUUID, SessionID: testSession, State: "queued"}}
	driver := newTestDriver(t, control)
	server := listenTestServer(t, driver)

	first := roundTrip(t, server.Path(), request)
	second := roundTrip(t, server.Path(), request)
	control.mu.Lock()
	calls := control.calls
	control.mu.Unlock()
	if first.Outcome != "succeeded" || second != first || calls != 1 {
		t.Fatalf("first = %+v, second = %+v, calls = %d", first, second, calls)
	}
	info, err := os.Stat(server.Path())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, %v", info, err)
	}
}

func TestPrivateServerRejectsUnknownAndMalformedFrames(t *testing.T) {
	control := &fakeController{}
	server := listenTestServer(t, newTestDriver(t, control))
	for name, payload := range map[string]string{
		"unknown":   `{"version":1,"unknown":true}` + "\n",
		"malformed": strings.Repeat("x", maximumFrame) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			connection, err := net.DialTimeout("unix", server.Path(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			_ = connection.SetDeadline(time.Now().Add(time.Second))
			if _, err = connection.Write([]byte(payload)); err != nil {
				t.Fatal(err)
			}
			if _, err = bufio.NewReader(connection).ReadBytes('\n'); err == nil {
				t.Fatal("invalid request received a response")
			}
		})
	}
	control.mu.Lock()
	calls := control.calls
	control.mu.Unlock()
	if calls != 0 {
		t.Fatalf("native calls = %d", calls)
	}
}

func TestPrivateServerPreservesWholeLargeInput(t *testing.T) {
	request := testRequest(t)
	request.Text = strings.Repeat("whole original input ", 5000)
	control := &fakeController{receipt: claude.Receipt{MessageID: request.CommandUUID, SessionID: testSession, State: "queued"}}
	server := listenTestServer(t, newTestDriver(t, control))
	response := roundTrip(t, server.Path(), request)
	if response.Outcome != "succeeded" {
		t.Fatalf("large input rejected: %+v", response)
	}
}

func TestListenRequiresPrivateOwnedDirectory(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(context.Background(), directory, newTestDriver(t, &fakeController{})); err == nil {
		t.Fatal("public directory accepted")
	}
	nested := filepath.Join(directory, "missing")
	if _, err := Listen(context.Background(), nested, newTestDriver(t, &fakeController{})); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func listenTestServer(t *testing.T, driver *Driver) *Server {
	t.Helper()
	directory, err := os.MkdirTemp("", "tu-cd.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(directory) })
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	server, err := Listen(context.Background(), directory, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("close server: %v", err)
		}
		if _, err := os.Lstat(server.Path()); !os.IsNotExist(err) {
			t.Errorf("driver socket remains after close: %v", err)
		}
	})
	return server
}

func roundTrip(t *testing.T, path string, request Request) Response {
	t.Helper()
	connection, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(time.Second))
	if err = writeFrame(connection, request); err != nil {
		t.Fatal(err)
	}
	var response Response
	if err = readFrame(bufio.NewReader(connection), &response); err != nil {
		t.Fatal(err)
	}
	return response
}

// The in-process path runs the very driver the private socket serves: a replay
// does not reach the controller twice.
func TestInProcessExecuteIsTheSocketsDriver(t *testing.T) {
	control := queuedController(t)
	server := listenTestServer(t, newTestDriver(t, control))
	request := testRequest(t)
	first := server.Execute(context.Background(), request)
	second := server.Execute(context.Background(), request)
	if first.Outcome != "succeeded" || second != first || control.calls != 1 {
		t.Fatalf("first=%+v second=%+v calls=%d", first, second, control.calls)
	}
}

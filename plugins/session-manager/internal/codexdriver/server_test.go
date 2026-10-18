package codexdriver

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrivateServerRoundTripAndReplay(t *testing.T) {
	control := successfulController()
	server := listenTestServer(t, newTestDriver(t, control))
	request := testRequest()
	first := roundTrip(t, server.Path(), request)
	second := roundTrip(t, server.Path(), request)
	control.mu.Lock()
	defer control.mu.Unlock()
	if first.Outcome != "succeeded" || second != first || control.readCalls != 1 || control.steerCalls != 1 {
		t.Fatalf("first=%+v second=%+v calls=%d/%d", first, second, control.readCalls, control.steerCalls)
	}
	info, err := os.Stat(server.Path())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, %v", info, err)
	}
}

func TestPrivateInputCarriesCompleteContentBeyondOldTextCap(t *testing.T) {
	control := successfulController()
	server := listenTestServer(t, newTestDriver(t, control))
	connection, err := net.DialTimeout("unix", server.Path(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(time.Second))
	request := testRequest()
	request.Text = strings.Repeat("Original full batch content. ", 4096)
	if err := json.NewEncoder(connection).Encode(request); err != nil {
		t.Fatal(err)
	}
	var response Response
	if err := readFrame(bufio.NewReader(connection), &response); err != nil {
		t.Fatal(err)
	}
	if response.Outcome != "succeeded" || control.text != request.Text || control.steerCalls != 1 {
		t.Fatalf("response=%+v bytes=%d calls=%d", response, len(control.text), control.steerCalls)
	}
}

func TestPrivateServerRejectsUnknownAndMalformedFrames(t *testing.T) {
	control := successfulController()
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
	defer control.mu.Unlock()
	if control.readCalls != 0 || control.steerCalls != 0 {
		t.Fatalf("calls = %d/%d", control.readCalls, control.steerCalls)
	}
}

func TestListenRequiresPrivateOwnedDirectory(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(context.Background(), directory, newTestDriver(t, successfulController())); err == nil {
		t.Fatal("public directory accepted")
	}
	nested := filepath.Join(directory, "missing")
	if _, err := Listen(context.Background(), nested, newTestDriver(t, successfulController())); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func listenTestServer(t *testing.T, driver *Driver) *Server {
	t.Helper()
	directory, err := os.MkdirTemp("", "tu-codex-driver.")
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

func TestRuntimeStatusPrivateSocketPreservesFacts(t *testing.T) {
	control := &runtimeController{fakeController: successfulController(), observation: runtimeFixture()}
	driver, err := New(testBinding, control)
	if err != nil {
		t.Fatal(err)
	}
	server := listenTestServer(t, driver)
	request := Request{Version: ProtocolVersion, MethodID: StatusMethodID, BindingID: testBinding, NativeThreadID: testThread}
	first := roundTrip(t, server.Path(), request)
	second := roundTrip(t, server.Path(), request)
	if first.Runtime == nil || second.Runtime == nil || !first.Runtime.Plan.ObservedAt.Equal(second.Runtime.Plan.ObservedAt) {
		t.Fatal("status refreshed source time")
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := net.DialTimeout("unix", server.Path(), time.Second); err == nil {
		t.Fatal("old socket survived close")
	}
	successor := listenTestServer(t, newTestDriver(t, successfulController()))
	if got := roundTrip(t, successor.Path(), request); got.Runtime != nil {
		t.Fatal("successor inherited old controller runtime")
	}
}

// The in-process path runs the very driver the private socket serves: the same
// request gets the same answer, a replay does not reach the controller twice,
// and the recording driver writes its record once.
func TestInProcessExecuteIsTheSocketsDriver(t *testing.T) {
	control := successfulController()
	server := listenTestServer(t, newTestDriver(t, control))
	request := testRequest()
	local := server.Execute(context.Background(), request)
	remote := roundTrip(t, server.Path(), request)
	control.mu.Lock()
	defer control.mu.Unlock()
	if local.Outcome != "succeeded" || remote != local || control.steerCalls != 1 {
		t.Fatalf("local=%+v remote=%+v steers=%d", local, remote, control.steerCalls)
	}
}

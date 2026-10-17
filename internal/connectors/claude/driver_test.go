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

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const (
	testBindingID = "bnd_0123456789abcdef0123456789abcdef"
	testInputID   = "inp_00000000000000000000000000"
)

func TestDriverCommandUUIDMatchesManagerVector(t *testing.T) {
	got, err := driverCommandUUID(testSessionID, testInputID)
	if err != nil {
		t.Fatal(err)
	}
	if got != "e643265a-95d9-53e8-8454-5f03168e2125" {
		t.Fatalf("driver command UUID = %q", got)
	}
}

func TestDriverClientRoundTrip(t *testing.T) {
	path, requests, closeServer := startDriverServer(t, func(request map[string]any) DriverResponse {
		return DriverResponse{
			Version: driverProtocolVersion, InputID: request["input_id"].(string),
			CommandUUID: request["command_uuid"].(string), NativeSessionID: request["native_session_id"].(string),
			Outcome: "succeeded", ReceiptState: "queued",
		}
	})
	defer closeServer()
	client, err := NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Execute(context.Background(), testInputID, "Do the work.")
	if err != nil || response.Outcome != "succeeded" {
		t.Fatalf("response = %+v, err = %v", response, err)
	}
	request := <-requests
	if request["version"] != float64(1) || request["binding_id"] != testBindingID || request["native_session_id"] != testSessionID ||
		request["input_id"] != testInputID || request["command_uuid"] != "e643265a-95d9-53e8-8454-5f03168e2125" || request["text"] != "Do the work." {
		t.Fatalf("request = %#v", request)
	}
}

func TestDriverManagedContextQueryIsSeparateFromNativeInput(t *testing.T) {
	value := connectorchat.ManagedContext{SessionHandle: "private-service-handle", SubjectNamespace: "claude", SubjectValue: testSessionID,
		Owner: connectorchat.ManagedControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: testBindingID, AcquisitionID: "one-acquisition", Revision: 1, EffectAuthority: connectorchat.EffectAuthority{CommandID: "cmd_fixture", Epoch: 1}}}
	path, requests, closeServer := startDriverServer(t, func(request map[string]any) DriverResponse {
		return DriverResponse{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "succeeded", ManagedContext: &value}
	})
	defer closeServer()
	client, err := NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.ManagedBootstrapContext(context.Background())
	if err != nil || got != value {
		t.Fatalf("managed bootstrap: %+v %v", got, err)
	}
	request := <-requests
	if request["method"] != "managed-context" || request["input_id"] != "" || request["command_uuid"] != "" || request["text"] != "" {
		t.Fatalf("context query submitted input: %#v", request)
	}
	response := DriverResponse{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "succeeded", ManagedContext: &value}
	if err := validateDriverResponse(response, "", "", testSessionID); err == nil {
		t.Fatal("private authority accepted as native receipt")
	}
}

// Each private reply has one shape: a managed-context reply carrying status
// fields is refused, as status refuses a managed context (review of f624930).
func TestDriverManagedContextRejectsStatusFields(t *testing.T) {
	value := connectorchat.ManagedContext{SessionHandle: "private-service-handle", SubjectNamespace: "claude", SubjectValue: testSessionID,
		Owner: connectorchat.ManagedControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: testBindingID, AcquisitionID: "one-acquisition", Revision: 1, EffectAuthority: connectorchat.EffectAuthority{CommandID: "cmd_fixture", Epoch: 1}}}
	path, requests, closeServer := startDriverServer(t, func(map[string]any) DriverResponse {
		return DriverResponse{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "succeeded", ManagedContext: &value,
			Status: "idle", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	})
	defer closeServer()
	client, err := NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := client.ManagedBootstrapContext(context.Background()); err == nil {
		t.Fatalf("mixed managed-context and status reply accepted: %+v", got)
	}
	<-requests
}

func TestDriverCancellationAfterWriteDoesNotWaitForNativeReceipt(t *testing.T) {
	release := make(chan struct{})
	path, requests, closeServer := startDriverServer(t, func(request map[string]any) DriverResponse {
		<-release
		return DriverResponse{}
	})
	defer closeServer()
	defer close(release)
	client, err := NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := client.Execute(ctx, testInputID, "whole original input"); result <- err }()
	select {
	case <-requests:
	case <-time.After(2 * time.Second):
		t.Fatal("private native request never arrived")
	}
	cancel()
	select {
	case err := <-result:
		var failure *DriverError
		if !errors.As(err, &failure) || !failure.OutcomeUnknown || failure.DefiniteNoEffect {
			t.Fatalf("post-write cancellation invented no effect: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation waited for the unrelated native receipt timeout")
	}
}

func TestDriverClientPreservesEffectBoundary(t *testing.T) {
	directory, err := os.MkdirTemp("", "tu-cdc.")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	if err = os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	client, err := NewDriverClient(filepath.Join(directory, "missing.sock"), testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Execute(context.Background(), testInputID, "text")
	var driverErr *DriverError
	if !errors.As(err, &driverErr) || !driverErr.DefiniteNoEffect || driverErr.OutcomeUnknown {
		t.Fatalf("connect error = %#v", err)
	}

	path, _, closeServer := startStallingDriverServer(t)
	defer closeServer()
	client, err = NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = client.Execute(ctx, testInputID, "text")
	if !errors.As(err, &driverErr) || driverErr.DefiniteNoEffect || !driverErr.OutcomeUnknown {
		t.Fatalf("post-write error = %#v", err)
	}
}

func TestDriverClientRejectsMismatchedResponseAsUnknown(t *testing.T) {
	path, _, closeServer := startDriverServer(t, func(request map[string]any) DriverResponse {
		return DriverResponse{Version: driverProtocolVersion, InputID: testInputID,
			CommandUUID: "223e4567-e89b-12d3-a456-426614174000", NativeSessionID: testSessionID,
			Outcome: "succeeded", ReceiptState: "queued"}
	})
	defer closeServer()
	client, err := NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Execute(context.Background(), testInputID, "text")
	var driverErr *DriverError
	if !errors.As(err, &driverErr) || !driverErr.OutcomeUnknown {
		t.Fatalf("response error = %#v", err)
	}
}

func startDriverServer(t *testing.T, respond func(map[string]any) DriverResponse) (string, <-chan map[string]any, func()) {
	t.Helper()
	directory, listener := newUnixListener(t)
	requests := make(chan map[string]any, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		var request map[string]any
		if err = json.NewDecoder(bufio.NewReader(connection)).Decode(&request); err != nil {
			return
		}
		requests <- request
		_ = json.NewEncoder(connection).Encode(respond(request))
	}()
	closeServer := func() {
		_ = listener.Close()
		<-done
		_ = os.RemoveAll(directory)
	}
	return listener.Addr().String(), requests, closeServer
}

func startStallingDriverServer(t *testing.T) (string, <-chan struct{}, func()) {
	t.Helper()
	directory, listener := newUnixListener(t)
	read := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		_, _ = bufio.NewReader(connection).ReadBytes('\n')
		close(read)
		<-time.After(100 * time.Millisecond)
	}()
	closeServer := func() {
		_ = listener.Close()
		<-done
		_ = os.RemoveAll(directory)
	}
	return listener.Addr().String(), read, closeServer
}

func newUnixListener(t *testing.T) (string, *net.UnixListener) {
	t.Helper()
	directory, err := os.MkdirTemp("", "tu-cdc.")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "driver.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(true)
	if err = os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	return directory, listener
}

// The managed status read sends no input and accepts only a well-formed
// status answer for its own session.
func TestDriverStatusQueryIsSeparateFromNativeInput(t *testing.T) {
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	ask := func(answer DriverResponse) (localroom.AgentStatus, map[string]any, error) {
		t.Helper()
		path, requests, closeServer := startDriverServer(t, func(map[string]any) DriverResponse { return answer })
		defer closeServer()
		client, err := NewDriverClient(path, testBindingID, testSessionID)
		if err != nil {
			t.Fatal(err)
		}
		status, err := client.Status(context.Background())
		return status.Activity, <-requests, err
	}
	status, request, err := ask(DriverResponse{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "succeeded", Status: "busy", ObservedAt: observed})
	if err != nil || status.Status != "busy" || status.ObservedAt == nil || status.ObservedAt.UTC().Format(time.RFC3339Nano) != observed {
		t.Fatalf("status: %+v %v", status, err)
	}
	if request["method"] != "status" || request["binding_id"] != testBindingID || request["input_id"] != "" || request["command_uuid"] != "" || request["text"] != "" {
		t.Fatalf("status query carried input: %#v", request)
	}
	for _, wrong := range []DriverResponse{
		{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "failed", Code: "invalid_request", Summary: "rejected"},
		{Version: driverProtocolVersion, NativeSessionID: "223e4567-e89b-12d3-a456-426614174000", Outcome: "succeeded", Status: "idle", ObservedAt: observed},
		{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "succeeded", Status: "sleeping", ObservedAt: observed},
		{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "succeeded", Status: "idle"},
		{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "succeeded", Status: "idle", ObservedAt: observed, ReceiptState: "queued"},
	} {
		if status, _, err := ask(wrong); err == nil {
			t.Fatalf("accepted %+v as %+v", wrong, status)
		}
	}
	if err := validateDriverResponse(DriverResponse{Version: driverProtocolVersion, InputID: "inp_x", CommandUUID: "c", NativeSessionID: testSessionID, Outcome: "succeeded", ReceiptState: "queued", Status: "idle"}, "inp_x", "c", testSessionID); err == nil {
		t.Fatal("a native receipt carrying a status was accepted")
	}
}

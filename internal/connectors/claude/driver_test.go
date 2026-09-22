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

const (
	testBindingID  = "bnd_0123456789abcdef0123456789abcdef"
	testDeliveryID = "del_00000000000000000000000000"
)

func TestDriverCommandUUIDMatchesManagerVector(t *testing.T) {
	got, err := driverCommandUUID(testSessionID, testDeliveryID)
	if err != nil {
		t.Fatal(err)
	}
	if got != "7373b325-44d4-5cb9-8782-2994f00144d7" {
		t.Fatalf("driver command UUID = %q", got)
	}
}

func TestDriverClientRoundTrip(t *testing.T) {
	path, requests, closeServer := startDriverServer(t, func(request map[string]any) DriverResponse {
		return DriverResponse{
			Version: driverProtocolVersion, DeliveryID: request["delivery_id"].(string),
			CommandUUID: request["command_uuid"].(string), NativeSessionID: request["native_session_id"].(string),
			Outcome: "succeeded", ReceiptState: "queued",
		}
	})
	defer closeServer()
	client, err := NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Execute(context.Background(), testDeliveryID, "Do the work.")
	if err != nil || response.Outcome != "succeeded" {
		t.Fatalf("response = %+v, err = %v", response, err)
	}
	request := <-requests
	if request["version"] != float64(1) || request["binding_id"] != testBindingID || request["native_session_id"] != testSessionID ||
		request["delivery_id"] != testDeliveryID || request["command_uuid"] != "7373b325-44d4-5cb9-8782-2994f00144d7" || request["text"] != "Do the work." {
		t.Fatalf("request = %#v", request)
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
	_, err = client.Execute(context.Background(), testDeliveryID, "text")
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
	_, err = client.Execute(ctx, testDeliveryID, "text")
	if !errors.As(err, &driverErr) || driverErr.DefiniteNoEffect || !driverErr.OutcomeUnknown {
		t.Fatalf("post-write error = %#v", err)
	}
}

func TestDriverClientRejectsMismatchedResponseAsUnknown(t *testing.T) {
	path, _, closeServer := startDriverServer(t, func(request map[string]any) DriverResponse {
		return DriverResponse{Version: driverProtocolVersion, DeliveryID: testDeliveryID,
			CommandUUID: "223e4567-e89b-12d3-a456-426614174000", NativeSessionID: testSessionID,
			Outcome: "succeeded", ReceiptState: "queued"}
	})
	defer closeServer()
	client, err := NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Execute(context.Background(), testDeliveryID, "text")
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

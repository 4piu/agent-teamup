package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"net"
	"os"
	"path/filepath"
	"testing"
)

const (
	testBindingID = "bnd_0123456789abcdef0123456789abcdef"
	testInputID   = "inp_00000000000000000000000000"
	testTurnID    = "223e4567-e89b-12d3-a456-426614174000"
)

func TestManagedDriverClientExactRoundTrip(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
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
	t.Cleanup(func() { _ = listener.Close() })
	serverResult := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			serverResult <- acceptErr
			return
		}
		defer connection.Close()
		var request struct {
			Version        int    `json:"version"`
			MethodID       string `json:"method_id"`
			BindingID      string `json:"binding_id"`
			NativeThreadID string `json:"native_thread_id"`
			InputID        string `json:"input_id"`
			Text           string `json:"text"`
		}
		if decodeErr := json.NewDecoder(bufio.NewReader(connection)).Decode(&request); decodeErr != nil {
			serverResult <- decodeErr
			return
		}
		if request.Version != managedDriverProtocolVersion || request.MethodID != SteerMethodID || request.BindingID != testBindingID || request.NativeThreadID != testThreadID || request.InputID != testInputID || request.Text != "bounded correction" {
			serverResult <- context.Canceled
			return
		}
		serverResult <- json.NewEncoder(connection).Encode(ManagedDriverResponse{
			Version: managedDriverProtocolVersion, InputID: request.InputID, NativeThreadID: request.NativeThreadID,
			ActiveTurnID: testTurnID, Outcome: "succeeded", ReceiptState: "steered",
		})
	}()

	client, err := NewManagedDriverClient(path, testBindingID, testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Execute(context.Background(), SteerMethodID, testInputID, "bounded correction")
	if err != nil || response.Outcome != "succeeded" || response.ActiveTurnID != testTurnID || response.NativeThreadID != testThreadID {
		t.Fatalf("response=%+v err=%v", response, err)
	}
	if err = <-serverResult; err != nil {
		t.Fatal(err)
	}
}

func TestManagedStartTurnClientRoundTrip(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "start.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(true)
	if err = os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	serverResult := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			serverResult <- acceptErr
			return
		}
		defer connection.Close()
		var request struct {
			Version        int    `json:"version"`
			MethodID       string `json:"method_id"`
			NativeThreadID string `json:"native_thread_id"`
			InputID        string `json:"input_id"`
		}
		if decodeErr := json.NewDecoder(bufio.NewReader(connection)).Decode(&request); decodeErr != nil {
			serverResult <- decodeErr
			return
		}
		if request.Version != managedDriverProtocolVersion || request.MethodID != StartTurnMethodID || request.NativeThreadID != testThreadID || request.InputID != testInputID {
			serverResult <- context.Canceled
			return
		}
		serverResult <- json.NewEncoder(connection).Encode(ManagedDriverResponse{
			Version: managedDriverProtocolVersion, InputID: request.InputID, NativeThreadID: request.NativeThreadID,
			ActiveTurnID: testTurnID, Outcome: "succeeded", ReceiptState: "turn_started",
		})
	}()
	client, err := NewManagedDriverClient(path, testBindingID, testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Execute(context.Background(), StartTurnMethodID, testInputID, "start new work")
	if err != nil || response.Outcome != "succeeded" || response.ReceiptState != "turn_started" || response.ActiveTurnID != testTurnID {
		t.Fatalf("start response=%+v err=%v", response, err)
	}
	if err = <-serverResult; err != nil {
		t.Fatal(err)
	}
}

func TestManagedDriverClientFaultBoundaries(t *testing.T) {
	if _, err := NewManagedDriverClient("relative", testBindingID, testThreadID); err == nil {
		t.Fatal("relative driver path accepted")
	}
	missing, err := NewManagedDriverClient(filepath.Join(t.TempDir(), "missing.sock"), testBindingID, testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = missing.Execute(context.Background(), SteerMethodID, testInputID, "message")
	failure, ok := err.(*ManagedDriverError)
	if !ok || !failure.DefiniteNoEffect || failure.OutcomeUnknown {
		t.Fatalf("missing endpoint error=%+v", err)
	}

	directory := t.TempDir()
	if err = os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "invalid.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(true)
	if err = os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			return
		}
		defer connection.Close()
		_, _ = bufio.NewReader(connection).ReadBytes('\n')
		_, _ = connection.Write([]byte(`{"version":1,"input_id":"wrong","native_thread_id":"` + testThreadID + `","outcome":"failed","code":"x","summary":"x"}` + "\n"))
	}()
	client, err := NewManagedDriverClient(path, testBindingID, testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Execute(context.Background(), SteerMethodID, testInputID, "message")
	failure, ok = err.(*ManagedDriverError)
	if !ok || failure.DefiniteNoEffect || !failure.OutcomeUnknown {
		t.Fatalf("invalid response error=%+v", err)
	}
	_ = listener.Close()
}

func TestManagedStatusPublishesOnlyCanonicalSupport(t *testing.T) {
	wire := roomtest.NewWire()
	_ = testSharedCodexRoom(t, wire, fakeManagedDriver{})
	var published string
	for _, request := range wire.Requests() {
		if request.Path == "/v1/session/agent-status" {
			published = request.Body
		}
	}
	var status struct {
		Status        string                                        `json:"status"`
		NativeSupport struct{ Start, Queue, Steer, Interrupt bool } `json:"native_support"`
	}
	if err := json.Unmarshal([]byte(published), &status); err != nil {
		t.Fatal(err)
	}
	if status.Status != "unknown" || !status.NativeSupport.Start || !status.NativeSupport.Steer || status.NativeSupport.Queue || status.NativeSupport.Interrupt {
		t.Fatalf("status=%+v", status)
	}
	var fields map[string]any
	_ = json.Unmarshal([]byte(published), &fields)
	for _, legacy := range []string{"methods", "availability", "work_state"} {
		if _, present := fields[legacy]; present {
			t.Fatalf("legacy field %s published", legacy)
		}
	}
}

type fakeManagedDriver struct {
	response ManagedDriverResponse
	err      error
}

func (driver fakeManagedDriver) Execute(context.Context, string, string, string) (ManagedDriverResponse, error) {
	return driver.response, driver.err
}

func (driver fakeManagedDriver) ManagedBootstrapContext(context.Context) (connectorchat.ManagedContext, error) {
	return connectorchat.ManagedContext{SessionHandle: "ses_managed", SubjectNamespace: SubjectNamespace, SubjectValue: testThreadID,
		Owner: connectorchat.ManagedControlOwner{ControlMode: "managed", ServiceID: "svc_fixture", EnablementRevision: 1,
			BindingID: testBindingID, AcquisitionID: "cmd_fixture/1", Revision: 1, EffectAuthority: connectorchat.EffectAuthority{CommandID: "cmd_fixture", Epoch: 1}}}, nil
}

package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

const (
	testBindingID  = "bnd_0123456789abcdef0123456789abcdef"
	testDeliveryID = "del_00000000000000000000000000"
	testTurnID     = "223e4567-e89b-12d3-a456-426614174000"
)

func TestSteerDriverClientExactRoundTrip(t *testing.T) {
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
			BindingID      string `json:"binding_id"`
			NativeThreadID string `json:"native_thread_id"`
			DeliveryID     string `json:"delivery_id"`
			Text           string `json:"text"`
		}
		if decodeErr := json.NewDecoder(bufio.NewReader(connection)).Decode(&request); decodeErr != nil {
			serverResult <- decodeErr
			return
		}
		if request.Version != steerDriverProtocolVersion || request.BindingID != testBindingID || request.NativeThreadID != testThreadID || request.DeliveryID != testDeliveryID || request.Text != "bounded correction" {
			serverResult <- context.Canceled
			return
		}
		serverResult <- json.NewEncoder(connection).Encode(SteerDriverResponse{
			Version: steerDriverProtocolVersion, DeliveryID: request.DeliveryID, NativeThreadID: request.NativeThreadID,
			ActiveTurnID: testTurnID, Outcome: "succeeded", ReceiptState: "steered",
		})
	}()

	client, err := NewSteerDriverClient(path, testBindingID, testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Execute(context.Background(), testDeliveryID, "bounded correction")
	if err != nil || response.Outcome != "succeeded" || response.ActiveTurnID != testTurnID || response.NativeThreadID != testThreadID {
		t.Fatalf("response=%+v err=%v", response, err)
	}
	if err = <-serverResult; err != nil {
		t.Fatal(err)
	}
}

func TestSteerDriverClientFaultBoundaries(t *testing.T) {
	if _, err := NewSteerDriverClient("relative", testBindingID, testThreadID); err == nil {
		t.Fatal("relative driver path accepted")
	}
	missing, err := NewSteerDriverClient(filepath.Join(t.TempDir(), "missing.sock"), testBindingID, testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = missing.Execute(context.Background(), testDeliveryID, "message")
	failure, ok := err.(*SteerDriverError)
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
		_, _ = connection.Write([]byte(`{"version":1,"delivery_id":"wrong","native_thread_id":"` + testThreadID + `","outcome":"failed","code":"x","summary":"x"}` + "\n"))
	}()
	client, err := NewSteerDriverClient(path, testBindingID, testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Execute(context.Background(), testDeliveryID, "message")
	failure, ok = err.(*SteerDriverError)
	if !ok || failure.DefiniteNoEffect || !failure.OutcomeUnknown {
		t.Fatalf("invalid response error=%+v", err)
	}
	_ = listener.Close()
}

func TestManagedStatusAdvertisesSteerSeparately(t *testing.T) {
	room := &localRoom{steer: fakeSteerDriver{}}
	var status struct {
		Methods []struct {
			MethodID string `json:"method_id"`
		} `json:"methods"`
	}
	if err := json.Unmarshal(room.agentStatusBody(), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Methods) != 2 || status.Methods[0].MethodID != QueueMethodID || status.Methods[1].MethodID != SteerMethodID {
		t.Fatalf("methods=%+v", status.Methods)
	}
	if methods := room.deliveryMethodIDs(); len(methods) != 2 || methods[0] != QueueMethodID || methods[1] != SteerMethodID {
		t.Fatalf("method ids=%v", methods)
	}
}

type fakeSteerDriver struct {
	response SteerDriverResponse
	err      error
}

func (driver fakeSteerDriver) Execute(context.Context, string, string) (SteerDriverResponse, error) {
	return driver.response, driver.err
}

package codex

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestManagedContextResponseCannotBecomeAnInputReceipt(t *testing.T) {
	value := connectorchat.ManagedContext{SessionHandle: "private-service-handle", SubjectNamespace: "codex", SubjectValue: testThreadID,
		Owner: connectorchat.ManagedControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: testBindingID, AcquisitionID: "one-acquisition", Revision: 1, EffectAuthority: connectorchat.EffectAuthority{CommandID: "cmd_fixture", Epoch: 1}}}
	response := ManagedDriverResponse{Version: managedDriverProtocolVersion, NativeThreadID: testThreadID, Outcome: "succeeded", ManagedContext: &value}
	if err := validateManagedDriverResponse(response, "codex/managed-context", "", testThreadID); err != nil {
		t.Fatal(err)
	}
	if err := validateManagedDriverResponse(response, StartTurnMethodID, "", testThreadID); err == nil {
		t.Fatal("private authority accepted as input receipt")
	}
	value.SubjectValue = testTurnID
	if err := validateManagedDriverResponse(response, "codex/managed-context", "", testThreadID); err == nil {
		t.Fatal("accepted context for another native identity")
	}
}

func TestManagedDriverCancellationAfterWriteIsPromptAndUncertain(t *testing.T) {
	directory, err := os.MkdirTemp("", "tu-mcd.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(directory) })
	path := filepath.Join(directory, "driver.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(true)
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	read, release, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		connection, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		defer connection.Close()
		if _, err := bufio.NewReader(connection).ReadBytes('\n'); err == nil {
			close(read)
		}
		<-release
	}()
	t.Cleanup(func() { close(release); _ = listener.Close(); <-exited })
	client, err := NewManagedDriverClient(path, testBindingID, testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.Execute(ctx, StartTurnMethodID, testInputID, "whole original input")
		result <- err
	}()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
		t.Fatal("private native request never arrived")
	}
	cancel()
	select {
	case err := <-result:
		var failure *ManagedDriverError
		if !errors.As(err, &failure) || !failure.OutcomeUnknown || failure.DefiniteNoEffect {
			t.Fatalf("post-write cancellation invented no effect: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation waited for the unrelated native receipt timeout")
	}
}

package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A partial native frame fails the controller and ends the process that can no longer be framed. That end is the
// manager's own doing, so it must read as a confirmed termination: Close after Done returns no error. Before, the
// "signal: terminated" of the process we signalled made Close fail, the manager's exit observer gave up, and the binding
// stayed `ready` with nothing visible while the next message hung (AT-150 T-2).
func TestPartialWriteTerminationIsAConfirmedExitForClose(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "claude")
	// A process that never reads its input, as a Claude that has stopped reading.
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 600\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	controller, err := Launch(context.Background(), LaunchOptions{Executable: script, Directory: dir, ExpectedSessionID: scriptedSession, CloseGrace: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = controller.Close(context.Background()) }()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	// Larger than any pipe buffer: part of the frame is written, the rest blocks until the deadline.
	_, err = controller.Submit(ctx, "11111111-1111-4111-8111-111111111111", strings.Repeat("x", 512*1024))
	native, ok := AsControllerError(err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("want a partial write (outcome unknown), got %v", err)
	}
	select {
	case <-controller.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the failed controller's process was not ended")
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := controller.Close(closeCtx); err != nil {
		t.Fatalf("Close after our own termination reported %v; the manager would not reconcile the binding", err)
	}
}

// A process that dies from a signal the manager did not send is still an error for Close: only terminate's own signal is
// the expected end of a failed controller (reviewer T2).
func TestUnexpectedSignalDeathIsStillACloseError(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 600\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	controller, err := Launch(context.Background(), LaunchOptions{Executable: script, Directory: dir, ExpectedSessionID: scriptedSession, CloseGrace: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(controller.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-controller.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the killed process was not reaped")
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := controller.Close(closeCtx); err == nil {
		t.Fatal("a signal death the manager did not cause was not reported by Close")
	}
}

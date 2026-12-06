package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsParentExitCancelsOnEOF(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	var inherited windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(read.Fd()),
		windows.CurrentProcess(), &inherited, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_PARENT_PIPE_FD", strconv.FormatUint(uint64(inherited), 10))
	ctx, stop, err := notifyParentExit(context.Background())
	if err != nil {
		windows.CloseHandle(inherited)
		t.Fatal(err)
	}
	defer stop()
	if _, present := os.LookupEnv(parentPipeEnvironment); present {
		t.Fatal("parent-exit marker was retained")
	}
	select {
	case <-ctx.Done():
		t.Fatal("watch ended while the write end was open")
	default:
	}
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("parent pipe EOF did not stop the launcher")
	}
}

func TestWindowsParentExitRejectsWriteEnd(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	t.Setenv(parentPipeEnvironment, strconv.FormatUint(uint64(write.Fd()), 10))
	_, stop, err := notifyParentExit(context.Background())
	if stop != nil {
		// Let any unexpectedly started watcher exit before closing the handle.
		read.Close()
		stop()
	}
	if err == nil || !strings.Contains(err.Error(), "read end") {
		t.Fatalf("write-end notification: %v", err)
	}
}

func TestWindowsParentExitStopWhileParentIsOpen(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	var inherited windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(read.Fd()),
		windows.CurrentProcess(), &inherited, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	t.Setenv(parentPipeEnvironment, strconv.FormatUint(uint64(inherited), 10))
	ctx, stop, err := notifyParentExit(context.Background())
	if err != nil {
		windows.CloseHandle(inherited)
		t.Fatal(err)
	}
	// Give the watcher a chance to enter its blocking read.
	time.Sleep(20 * time.Millisecond)
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stopping the watcher waited for the parent to close the pipe")
	}
	if ctx.Err() != context.Canceled {
		t.Fatalf("stopped watch context: %v", ctx.Err())
	}
}

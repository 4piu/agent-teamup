package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDarwinParentPipeCancelsOnEOF(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	// The inherited descriptor is owned by notifyParentExit.
	fd, err := unix.Dup(int(reader.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(parentPipeEnvironment, strconv.Itoa(fd))
	ctx, stop, err := notifyParentExit(context.Background())
	if err != nil {
		_ = unix.Close(fd)
		t.Fatal(err)
	}
	defer stop()
	if _, present := os.LookupEnv(parentPipeEnvironment); present {
		t.Fatal("parent-exit marker was retained")
	}
	select {
	case <-ctx.Done():
		t.Fatal("watch ended while the parent write end was open")
	default:
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("closing the parent write end did not cancel the context")
	}
}

func TestDarwinParentPipeRefusesWriteEnd(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	t.Setenv(parentPipeEnvironment, strconv.Itoa(int(writer.Fd())))
	_, stop, err := notifyParentExit(context.Background())
	if stop != nil {
		stop()
	}
	if err == nil || !strings.Contains(err.Error(), "not a read end") {
		t.Fatalf("write-end result = %v, want a read-end error", err)
	}
	if _, present := os.LookupEnv(parentPipeEnvironment); present {
		t.Fatal("invalid parent-exit marker was retained")
	}
}

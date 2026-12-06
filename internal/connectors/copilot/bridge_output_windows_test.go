package copilot

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsCopilotBridgeCancelsBlockedInheritedPipeWrite(t *testing.T) {
	var reader, writer windows.Handle
	if err := windows.CreatePipe(&reader, &writer, nil, 4096); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(reader)
	file := os.NewFile(uintptr(writer), "blocking bridge pipe")
	defer file.Close()
	output, closeOutput, err := bridgeOutput(file)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOutput()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := output.(*windowsBridgeOutput).WriteContext(ctx, bytes.Repeat([]byte{'a'}, 196000))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("blocked write returned %v", err)
		}
	case <-time.After(3 * time.Second):
		// Closing the unread peer also unblocks the write on failure.
		windows.CloseHandle(reader)
		t.Fatal("bridge write outlived its timeout")
	}
}

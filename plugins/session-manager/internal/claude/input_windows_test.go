package claude

import (
	"errors"
	"os"
	"testing"
	"time"
)

func testInputPipe() (*os.File, testDeadlineWriter, error) { return newInputPipe(true) }

func fillTestPipe(t *testing.T, pipe testDeadlineWriter) int {
	t.Helper()
	if err := pipe.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	count, err := pipe.Write(make([]byte, inputCapacity))
	if err != nil || count != inputCapacity {
		t.Fatalf("saturate pipe: %d bytes, %v", count, err)
	}
	if err := pipe.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestWindowsInputCloseCancelsAnUnboundedWrite(t *testing.T) {
	reader, writer, err := newInputPipe(true)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	fillTestPipe(t, writer)
	result := make(chan error, 1)
	go func() {
		_, err := writer.Write([]byte("blocked"))
		result <- err
	}()
	waitFor(t, func() bool {
		writer.mu.Lock()
		defer writer.mu.Unlock()
		return writer.pending != nil
	})
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, os.ErrClosed) {
			t.Fatalf("pending write returned %v, want closed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending write survived close")
	}
}

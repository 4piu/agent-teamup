//go:build linux || darwin

package claude

import (
	"errors"
	"os"
	"testing"
	"time"
)

func testInputPipe() (*os.File, testDeadlineWriter, error) { return os.Pipe() }

func fillTestPipe(t *testing.T, pipe testDeadlineWriter) int {
	t.Helper()
	if err := pipe.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	full, writeErr := pipe.Write(make([]byte, 1<<20))
	if err := pipe.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(writeErr, os.ErrDeadlineExceeded) || full == 0 {
		t.Fatalf("saturate pipe: %d bytes, %v", full, writeErr)
	}
	return full
}

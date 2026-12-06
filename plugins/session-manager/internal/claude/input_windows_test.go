package claude

import (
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

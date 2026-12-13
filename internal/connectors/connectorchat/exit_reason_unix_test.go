//go:build !windows

package connectorchat

import (
	"context"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The stop signal that cancels the connector's context is the reason recorded,
// every time, with no second subscriber that could miss it.
func TestStopContextRecordsTheSignalThatCancelledIt(t *testing.T) {
	for i := 0; i < 50; i++ {
		ResetExitReasonForTest()
		ctx, stop := StopContext(context.Background())
		if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("the signal did not cancel the context")
		}
		NoteMCPEnd(ctx, nil)
		stop()
		if got := ExitReason(); got != "asked to stop (SIGTERM)" {
			t.Fatalf("round %d: reason = %q", i, got)
		}
	}
	ResetExitReasonForTest()
}

// A connector whose input ends, with no MCP loop to note it, still says why.
func TestWatchedInputEndIsTheExitReason(t *testing.T) {
	ResetExitReasonForTest()
	t.Cleanup(ResetExitReasonForTest)
	input := WatchInput(strings.NewReader(""))
	if _, ok := input.(io.Closer); ok {
		t.Fatal("a reader that cannot be closed became closable")
	}
	_, _ = input.Read(make([]byte, 1))
	if got := ExitReason(); got != "the app closed Teamup's input" {
		t.Fatalf("reason = %q", got)
	}
	closable := WatchInput(io.NopCloser(strings.NewReader("")))
	if _, ok := closable.(io.Closer); !ok {
		t.Fatal("a closable reader lost its Close")
	}
}

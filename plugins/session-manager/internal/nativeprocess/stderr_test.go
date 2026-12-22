//go:build unix

package nativeprocess

import (
	"bytes"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func TestCaptureStderrKeepsWhatTheProcessWroteBeforeExit(t *testing.T) {
	cmd := exec.Command("sh", "-c", "echo line one >&2; echo refused as root >&2; exit 1")
	var sink lockedBuffer
	capture, err := CaptureStderr(cmd, &sink)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		capture.Abort()
		t.Fatal(err)
	}
	capture.Started()
	waitErr := cmd.Wait()
	capture.Finish()
	if waitErr == nil || waitErr.Error() != "exit status 1" {
		t.Fatalf("Wait = %v", waitErr)
	}
	if got := sink.String(); got != "line one\nrefused as root\n" {
		t.Fatalf("stderr = %q", got)
	}
}

func TestCaptureStderrDoesNotWaitForADescendantHoldingThePipe(t *testing.T) {
	cmd := exec.Command("sh", "-c", "echo before >&2; sleep 2 & exit 3")
	var sink lockedBuffer
	capture, err := CaptureStderr(cmd, &sink)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		capture.Abort()
		t.Fatal(err)
	}
	capture.Started()
	started := time.Now()
	_ = cmd.Wait()
	capture.Finish()
	if took := time.Since(started); took > StderrDrainBound+2*time.Second {
		t.Fatalf("exit report waited %v for a descendant", took)
	}
	if !strings.Contains(sink.String(), "before") {
		t.Fatalf("stderr = %q", sink.String())
	}
}

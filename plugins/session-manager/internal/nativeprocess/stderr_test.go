//go:build unix

package nativeprocess

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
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

func TestDrainBoundsTheWaitForADescendantHoldingThePipes(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	cmd := exec.Command("sh", "-c", "echo before >&2; sleep 8 & echo $! > "+pidFile+"; exit 3")
	t.Cleanup(func() {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	var sink lockedBuffer
	capture, err := CaptureStderr(cmd, &sink)
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := OwnStdout(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		capture.Abort()
		stdout.Abort()
		t.Fatal(err)
	}
	capture.Started()
	stdout.Started()
	read := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, stdout.Reader); close(read) }()
	_ = cmd.Wait()
	started := time.Now()
	Drain([]<-chan struct{}{read, capture.Done()}, stdout.Close, capture.Close)
	took := time.Since(started)
	// The descendant holds both pipes for eight seconds; the report waits the
	// bound and not much longer.
	if took < 900*time.Millisecond || took > 2*time.Second {
		t.Fatalf("drain took %v, want about one second", took)
	}
	if !strings.Contains(sink.String(), "before") {
		t.Fatalf("stderr = %q", sink.String())
	}
}

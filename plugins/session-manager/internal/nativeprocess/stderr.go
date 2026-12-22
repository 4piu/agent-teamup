package nativeprocess

import (
	"io"
	"os"
	"os/exec"
	"time"
)

// StderrDrainBound is how long after a process ends its standard error is
// still read to the end; a descendant that keeps the pipe open must not delay
// the report of the exit.
const StderrDrainBound = time.Second

// StderrCapture copies a child's standard error to a sink through a pipe the
// caller owns, so reading it never races with Wait closing the read end.
type StderrCapture struct {
	reader, writer *os.File
	done           chan struct{}
}

// CaptureStderr points cmd's standard error at a new pipe and starts copying
// it to sink. Call Started after cmd.Start succeeds, or Abort when it fails.
func CaptureStderr(cmd *exec.Cmd, sink io.Writer) (*StderrCapture, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = writer
	c := &StderrCapture{reader: reader, writer: writer, done: make(chan struct{})}
	go func() {
		_, _ = io.Copy(sink, reader)
		close(c.done)
	}()
	return c, nil
}

// Started closes this process's copy of the write end, so the pipe ends when
// the child and its descendants close theirs.
func (c *StderrCapture) Started() { _ = c.writer.Close() }

// Abort releases the pipe of a process that never started.
func (c *StderrCapture) Abort() {
	_ = c.writer.Close()
	_ = c.reader.Close()
	<-c.done
}

// Finish waits up to StderrDrainBound for the copy to reach the end of the
// pipe, then releases it. Call it after Wait returned.
func (c *StderrCapture) Finish() {
	timer := time.NewTimer(StderrDrainBound)
	defer timer.Stop()
	select {
	case <-c.done:
	case <-timer.C:
	}
	_ = c.reader.Close()
	<-c.done
}

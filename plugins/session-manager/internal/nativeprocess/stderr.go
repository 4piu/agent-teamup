package nativeprocess

import (
	"io"
	"os"
	"os/exec"
	"time"
)

// StderrDrainBound is how long after a process ends its output is still read
// to the end; a descendant that keeps a pipe open must not delay the report of
// the exit.
const StderrDrainBound = time.Second

// OwnedOutput is a pipe this process owns for a child's standard output or
// standard error. Because exec doesn't copy it, Wait returns when the process
// ends and never closes the read end under a reader that has not finished.
type OwnedOutput struct {
	// Reader is the read end; the caller reads it to its end.
	Reader         *os.File
	writer         *os.File
	done           chan struct{}
	ownsCopyToSink bool
}

// OwnStdout points cmd's standard output at a new pipe. Call Started after
// cmd.Start succeeds, or Abort when it fails.
func OwnStdout(cmd *exec.Cmd) (*OwnedOutput, error) {
	o, err := newOwnedOutput()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = o.writer
	return o, nil
}

func newOwnedOutput() (*OwnedOutput, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &OwnedOutput{Reader: reader, writer: writer, done: make(chan struct{})}, nil
}

// Started closes this process's copy of the write end, so the pipe ends when
// the child and its descendants close theirs.
func (o *OwnedOutput) Started() { _ = o.writer.Close() }

// Abort releases the pipe of a process that never started.
func (o *OwnedOutput) Abort() {
	_ = o.writer.Close()
	_ = o.Reader.Close()
	if o.ownsCopyToSink {
		<-o.done
	}
}

// Close releases the read end, which ends a read still blocked on it.
func (o *OwnedOutput) Close() { _ = o.Reader.Close() }

// Done is closed when the copy to the sink reached the end of the pipe or the
// read end was closed. It is only meaningful for CaptureStderr.
func (o *OwnedOutput) Done() <-chan struct{} { return o.done }

// StderrCapture copies a child's standard error to a sink through a pipe the
// caller owns, so reading it never races with Wait.
type StderrCapture = OwnedOutput

// CaptureStderr points cmd's standard error at a new pipe and starts copying
// it to sink. Call Started after cmd.Start succeeds, or Abort when it fails.
func CaptureStderr(cmd *exec.Cmd, sink io.Writer) (*StderrCapture, error) {
	o, err := newOwnedOutput()
	if err != nil {
		return nil, err
	}
	o.ownsCopyToSink = true
	cmd.Stderr = o.writer
	go func() {
		_, _ = io.Copy(sink, o.Reader)
		close(o.done)
	}()
	return o, nil
}

// Finish drains the standard error copy after Wait returned; see Drain.
func (o *OwnedOutput) Finish() { Drain([]<-chan struct{}{o.done}, o.Close) }

// Drain waits until every done channel is closed, but at most StderrDrainBound
// in all, then runs each closer so a reader still blocked on a pipe that a
// descendant holds open ends, and waits for the readers to return. Call it
// after Wait returned.
func Drain(dones []<-chan struct{}, closers ...func()) {
	timer := time.NewTimer(StderrDrainBound)
	defer timer.Stop()
	expired := false
	for _, done := range dones {
		if expired {
			break
		}
		select {
		case <-done:
		case <-timer.C:
			expired = true
		}
	}
	for _, closer := range closers {
		closer()
	}
	for _, done := range dones {
		<-done
	}
}

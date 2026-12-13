package connectorchat

import (
	"context"
	"io"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// A connector process serves one MCP connection. When that connection ends the
// process exits, and the reason is written to the connector's diagnostics as
// the room session closes. The MCP loop records the reason here; the room
// reads it when it closes the session.
var (
	exitReason atomic.Pointer[string]
	inputEnded atomic.Bool
	signalName atomic.Pointer[string]
)

const (
	reasonInputEnded      = "the app closed Teamup's input"
	reasonConnectionEnded = "the app ended the MCP connection"
)

// WatchInput wraps the MCP input so the end of standard input is noticed.
// A reader that can be closed stays closable, so callers that close their
// input to stop a blocked read keep working.
func WatchInput(input io.Reader) io.Reader {
	if closer, ok := input.(io.Closer); ok {
		return &watchedCloser{watchedInput: watchedInput{input: input}, closer: closer}
	}
	return &watchedInput{input: input}
}

type watchedCloser struct {
	watchedInput
	closer io.Closer
}

func (w *watchedCloser) Close() error { return w.closer.Close() }

// StopContext is signal.NotifyContext for a connector process: the stop
// signal that cancels the context is the one recorded as the reason, so the
// two can never disagree.
func StopContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case sig := <-signals:
			recordSignal(sig)
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() { signal.Stop(signals); cancel() }
}

type watchedInput struct{ input io.Reader }

func (w *watchedInput) Read(p []byte) (int, error) {
	n, err := w.input.Read(p)
	if err == io.EOF {
		inputEnded.Store(true)
	}
	return n, err
}

func recordSignal(sig os.Signal) {
	name := "SIGTERM"
	if sig == os.Interrupt {
		name = "SIGINT"
	}
	signalName.Store(&name)
}

// NoteMCPEnd records why the MCP connection ended. The first reason stands.
func NoteMCPEnd(ctx context.Context, _ error) {
	reason := reasonConnectionEnded
	if name := signalName.Load(); name != nil && ctx.Err() != nil {
		reason = "asked to stop (" + *name + ")"
	} else if inputEnded.Load() {
		reason = reasonInputEnded
	}
	exitReason.CompareAndSwap(nil, &reason)
}

// ExitReason is why this process is ending, or "" while it runs. A noted MCP
// end wins; otherwise a stop signal or the end of the watched input says it.
func ExitReason() string {
	if reason := exitReason.Load(); reason != nil {
		return *reason
	}
	if name := signalName.Load(); name != nil {
		return "asked to stop (" + *name + ")"
	}
	if inputEnded.Load() {
		return reasonInputEnded
	}
	return ""
}

// ResetExitReasonForTest clears the process-wide exit record between tests.
func ResetExitReasonForTest() {
	exitReason.Store(nil)
	inputEnded.Store(false)
	signalName.Store(nil)
}

// RecordSignalForTest stands in for a delivered stop signal.
func RecordSignalForTest(sig os.Signal) { recordSignal(sig) }

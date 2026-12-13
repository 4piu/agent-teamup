package connectorchat

import (
	"context"
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
)

// A connector process serves one MCP connection. When that connection ends the
// process exits, and the reason is written to the connector's diagnostics as
// the room session closes. The MCP loop records the reason here; the room
// reads it when it closes the session.
var (
	exitReason   atomic.Pointer[string]
	inputEnded   atomic.Bool
	signalName   atomic.Pointer[string]
	signalWatch  sync.Once
	signalNotify = func(c chan<- os.Signal, sig ...os.Signal) { signal.Notify(c, sig...) }
)

const (
	reasonInputEnded      = "the app closed Teamup's input"
	reasonConnectionEnded = "the app ended the MCP connection"
)

// WatchInput wraps the MCP input so the end of standard input is noticed. It
// also starts watching for the stop signals the connector's own handler takes.
func WatchInput(input io.Reader) io.Reader {
	signalWatch.Do(func() {
		signals := make(chan os.Signal, 4)
		signalNotify(signals, os.Interrupt, syscall.SIGTERM)
		go func() {
			for sig := range signals {
				recordSignal(sig)
			}
		}()
	})
	return &watchedInput{input: input}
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

// ExitReason is why this process's MCP connection ended, or "" while it runs.
func ExitReason() string {
	if reason := exitReason.Load(); reason != nil {
		return *reason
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

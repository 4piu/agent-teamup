package copilot

import (
	"context"
	"io"
	"os"
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

var cancelSynchronousIO = windows.NewLazySystemDLL("kernel32.dll").NewProc("CancelSynchronousIo")

func bridgeOutput(output io.Writer) (io.Writer, func(), error) {
	file, ok := output.(*os.File)
	if !ok {
		return output, func() {}, nil
	}
	var duplicate windows.Handle
	process := windows.CurrentProcess()
	if err := windows.DuplicateHandle(process, windows.Handle(file.Fd()), process, &duplicate,
		0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, nil, err
	}
	bridge := &windowsBridgeOutput{File: os.NewFile(uintptr(duplicate), file.Name())}
	return bridge, func() { _ = bridge.Close() }, nil
}

type windowsBridgeOutput struct{ *os.File }

// WriteContext cancels the synchronous inherited pipe write on the exact
// OS thread that issued it. Join cancellation before allowing another write.
func (w *windowsBridgeOutput) WriteContext(ctx context.Context, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if ctx.Done() == nil {
		return w.Write(data)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	thread, err := windows.OpenThread(windows.THREAD_TERMINATE, false, windows.GetCurrentThreadId())
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(thread)
	done, joined := make(chan struct{}), make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(joined)
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			// Cancellation can race the start of WriteFile. Retry until it
			// has returned, including if the first request found no I/O.
			_, _, _ = cancelSynchronousIO.Call(uintptr(thread))
			select {
			case <-done:
				return
			case <-tick.C:
			}
		}
	})
	n, err := w.Write(data)
	close(done)
	if !stop() {
		<-joined
	}
	if ctx.Err() != nil && err != nil {
		return n, ctx.Err()
	}
	return n, err
}

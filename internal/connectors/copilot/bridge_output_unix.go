//go:build !windows

package copilot

import (
	"golang.org/x/sys/unix"
	"io"
	"os"
	"time"
)

// The inherited stdout File is normally in blocking mode and is not in Go's
// poller. Duplicate it into a pollable, nonblocking File before the first
// bridge write, so cancellation deadlines interrupt an actual OS pipe Write.
func bridgeOutput(output io.Writer) (io.Writer, func(), error) {
	file, ok := output.(*os.File)
	if !ok {
		return output, func() {}, nil
	}
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	var fd int
	var dupErr error
	if err = raw.Control(func(original uintptr) {
		fd, dupErr = unix.FcntlInt(original, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return nil, nil, err
	}
	if dupErr != nil {
		return nil, nil, dupErr
	}
	if err = unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, nil, err
	}
	pollable := os.NewFile(uintptr(fd), file.Name())
	if err = pollable.SetWriteDeadline(time.Time{}); err != nil {
		_ = pollable.Close()
		return nil, nil, err
	}
	return pollable, func() { _ = pollable.Close() }, nil
}

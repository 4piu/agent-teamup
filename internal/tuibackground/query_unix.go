//go:build unix

package tuibackground

import (
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"
)

// queryBackgroundDark asks the terminal for its background colour (OSC 11) and waits at most
// total for the whole answer. Reads are polled, so no goroutine is left holding the input.
func queryBackgroundDark(stdin, stdout *os.File, total time.Duration) (dark, ok bool) {
	state, err := term.MakeRaw(stdin.Fd())
	if err != nil {
		return false, false
	}
	defer func() { _ = term.Restore(stdin.Fd(), state) }()
	if _, err := stdout.WriteString("\x1b]11;?\x07"); err != nil {
		return false, false
	}
	deadline := time.Now().Add(total)
	var reply strings.Builder
	buf := make([]byte, 128)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return false, false
		}
		fds := []unix.PollFd{{Fd: int32(stdin.Fd()), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, int(left/time.Millisecond)+1)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return false, false
		}
		count, err := unix.Read(int(stdin.Fd()), buf)
		if err != nil || count == 0 {
			return false, false
		}
		reply.Write(buf[:count])
		if dark, ok := parseBackgroundReply(reply.String()); ok {
			return dark, true
		}
	}
}

package adapter

import (
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"strings"
	"unicode"
	"unicode/utf8"
)

// StderrTailBytes is StderrTail's bound.
const StderrTailBytes = 4096

// AppExitError reports that the app's own process ended. It is the Err of an
// Exited event, and the error Start or Attach returns when the process ended
// before the call could finish.
type AppExitError struct {
	// Status is the process's end as os/exec reports it: "exit status 1",
	// "signal: killed"; "exit status 0" when Wait returned nil.
	Status string
	// Stderr is StderrTail of what the process wrote to its standard error.
	Stderr string
	// Err is the adapter's other evidence about the same end, kept for
	// Classify; nil when there is none.
	Err error
}

// NewAppExit builds the AppExitError for a process that ended with waitErr
// (nil for a clean exit) after writing rawStderr. other is the adapter's
// other evidence about the same end, or nil.
func NewAppExit(waitErr error, rawStderr string, other error) *AppExitError {
	status := "exit status 0"
	if waitErr != nil {
		status = waitErr.Error()
	}
	return &AppExitError{Status: status, Stderr: StderrTail(rawStderr), Err: other}
}

func (e *AppExitError) Error() string {
	if e.Stderr == "" {
		return e.Status + ", nothing on stderr"
	}
	return e.Status + ": " + e.Stderr
}

func (e *AppExitError) Unwrap() error { return e.Err }

// StderrTail returns the end of an app's standard error as one log-safe line.
// The empty string means the app wrote nothing but blank lines.
func StderrTail(raw string) string {
	var lines []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		line = strings.TrimRightFunc(line, unicode.IsSpace)
		if line == "" {
			continue
		}
		lines = append(lines, cleanStderrLine(line))
	}
	if len(lines) == 0 {
		return ""
	}
	last := lines[len(lines)-1]
	if len(last) > StderrTailBytes {
		start := len(last) - StderrTailBytes
		for start < len(last) && !utf8.RuneStart(last[start]) {
			start++
		}
		return last[start:]
	}
	total, first := len(last), len(lines)-1
	for first > 0 && total+3+len(lines[first-1]) <= StderrTailBytes {
		first--
		total += 3 + len(lines[first])
	}
	return strings.Join(lines[first:], " | ")
}

// cleanStderrLine replaces invalid UTF-8 and control characters other than
// tab with U+FFFD.
func cleanStderrLine(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		i += size
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) && r != '\t' {
			r = utf8.RuneError
		}
		b.WriteRune(r)
	}
	return b.String()
}

// AppExitOf is the error an Exited event carries for the end err describes: a
// *nativeprocess.ProcessExit becomes an AppExitError with the same status,
// standard error tail and other evidence; any other error is the other
// evidence of an end whose status is that error's text.
func AppExitOf(err error) *AppExitError {
	var exit *nativeprocess.ProcessExit
	if errors.As(err, &exit) {
		return NewAppExit(exit.Wait, exit.Stderr, exit.Err)
	}
	return NewAppExit(err, "", err)
}

// ExitSettleBound is how long an observer whose event stream failed waits for
// the app's process to be reported ended before it calls the failure an app
// error: the process's exit and its standard error drain follow the closing of
// its streams by at most the drain bound.
var ExitSettleBound = 2 * nativeprocess.StderrDrainBound

// ProcessEnded reports whether the app's process ended: at once when done is
// closed, and, for a native that reports its process's exit (one with an Exit
// method), within ExitSettleBound of a transport failure that may be the
// process ending.
func ProcessEnded(native any, done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
	}
	if _, ok := native.(interface {
		Exit() *nativeprocess.ProcessExit
	}); !ok {
		return false
	}
	timer := time.NewTimer(ExitSettleBound)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

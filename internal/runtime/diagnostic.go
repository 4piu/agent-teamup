//go:build linux

package runtime

import (
	"fmt"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	serverLog         = "server.log"
	serverPreviousLog = "server.previous.log"
)

// openServerLog appends to the current private log and removes retired names.
func openServerLog(logDir string) (*os.File, error) {
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return nil, err
	}
	for _, legacy := range []string{"server.stderr.log", "latest-startup.json", serverPreviousLog} {
		if err := os.Remove(filepath.Join(logDir, legacy)); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	path := filepath.Join(logDir, serverLog)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(filepath.Join(logDir, serverLog), os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
}

func prepareServerLog(logDir, version string, started time.Time, warnings io.Writer) (*os.File, error) {
	file, err := openServerLog(logDir)
	if err == nil {
		writer := logrotate.New(filepath.Join(logDir, serverLog), func() logrotate.Policy {
			s := configprovider.SavedSettings(filepath.Dir(filepath.Dir(logDir)))
			return logrotate.Policy{MaxBytes: s.LogMaxBytes, Keep: int(s.LogKeep)}
		}, warnings)
		suffix := ""
		if profilingEnabled() {
			suffix = " (profiling on)"
		}
		if _, writeErr := fmt.Fprintf(writer, "Teamup %s starting at %s%s\n", version, started.UTC().Format(time.RFC3339), suffix); writeErr == nil {
			writer.Close()
			file.Close()
			return openServerLog(logDir)
		} else {
			err = writeErr
			_ = file.Close()
		}
	}
	_, _ = fmt.Fprintf(warnings, "Couldn't write logs/server.log: %v. Teamup is running without a log.\n", err)
	return os.OpenFile(os.DevNull, os.O_WRONLY, 0)
}

// serverStartupFailure is the last line the child printed, whole, for a
// starter whose wait for readiness failed; empty when it printed nothing. The
// latest start's diagnostic is read whole rather than cut to a budget.
func serverStartupFailure(logDir string) string {
	data, err := os.ReadFile(filepath.Join(logDir, serverLog))
	if err != nil {
		return ""
	}
	lines := strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' || r == '\r' })
	if len(lines) == 0 {
		return ""
	}
	// The child prints as the teamup command does; the starter adds its own prefix.
	return strings.TrimPrefix(strings.TrimSpace(lines[len(lines)-1]), "teamup: ")
}

// childExited reports whether the started child has already exited (it stays
// a zombie, with its start identity, until it is waited for).
func childExited(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	end := strings.LastIndexByte(string(data), ')')
	return end < 0 || end+2 >= len(data) || data[end+2] == 'Z' || data[end+2] == 'X'
}

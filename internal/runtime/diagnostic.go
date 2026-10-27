//go:build linux

package runtime

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	serverLog         = "server.log"
	serverPreviousLog = "server.previous.log"
)

// openServerLog rotates the prior start and atomically installs a new private
// current log. Renaming entries never follows a symlink at either name.
func openServerLog(logDir string) (*os.File, error) {
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, err
	}
	for _, legacy := range []string{"server.stderr.log", "latest-startup.json"} {
		if err := os.Remove(filepath.Join(logDir, legacy)); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	current := filepath.Join(logDir, serverLog)
	previous := filepath.Join(logDir, serverPreviousLog)
	if info, err := os.Lstat(current); err == nil && info.IsDir() {
		return nil, fmt.Errorf("%s is a directory", current)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.Rename(current, previous); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	file, err := os.CreateTemp(logDir, ".server-log-*")
	if err != nil {
		return nil, err
	}
	if err := os.Rename(file.Name(), current); err != nil {
		file.Close()
		os.Remove(file.Name())
		return nil, err
	}
	return file, nil
}

func prepareServerLog(logDir, version string, started time.Time, warnings io.Writer) (*os.File, error) {
	file, err := openServerLog(logDir)
	if err == nil {
		if _, writeErr := fmt.Fprintf(file, "Teamup %s starting at %s\n", version, started.UTC().Format(time.RFC3339)); writeErr == nil {
			return file, nil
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

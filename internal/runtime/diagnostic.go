//go:build linux

package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// startupDiagnostic deliberately lists only non-secret startup facts. One
// atomically replaced record gives the latest successful startup without a
// growing command log or stale history after project moves.
type startupDiagnostic struct {
	Time              time.Time `json:"time"`
	RoomID            string    `json:"room_id"`
	ExecutableVersion string    `json:"executable_version"`
	ProtocolVersion   int       `json:"protocol_version"`
	OnDemand          bool      `json:"on_demand"`
	ManualHold        bool      `json:"manual_hold"`
	IdleGrace         string    `json:"idle_grace"`
}

func writeStartupDiagnostic(logDir string, record startupDiagnostic) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(data) > 1024 {
		return fmt.Errorf("startup diagnostic exceeds 1024 bytes")
	}
	temporary, err := os.CreateTemp(logDir, ".startup-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := temporary.Write(append(data, '\n')); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, filepath.Join(logDir, "latest-startup.json")); err != nil {
		return err
	}
	directory, err := os.Open(logDir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// serverStderrLog receives the server child's standard error. It is replaced
// at each start, so it holds what the latest start printed: in practice its
// startup failure, since a running server writes nothing there.
const serverStderrLog = "server.stderr.log"

// openServerStderr makes a new private file and renames it into place, so a
// symlink or other entry at the log's name is replaced, never followed and
// emptied.
func openServerStderr(logDir string) (*os.File, error) {
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(logDir, ".server-stderr-*")
	if err != nil {
		return nil, err
	}
	if err := os.Rename(file.Name(), filepath.Join(logDir, serverStderrLog)); err != nil {
		file.Close()
		os.Remove(file.Name())
		return nil, err
	}
	return file, nil
}

// serverStartupFailure is the last line the child printed, whole, for a
// starter whose wait for readiness failed; empty when it printed nothing. The
// file holds only the latest start's output (a running server writes nothing
// there), so it is read whole rather than cut to a budget.
func serverStartupFailure(logDir string) string {
	data, err := os.ReadFile(filepath.Join(logDir, serverStderrLog))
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

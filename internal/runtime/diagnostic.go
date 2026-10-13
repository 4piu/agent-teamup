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

func openServerStderr(logDir string) (*os.File, error) {
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(logDir, serverStderrLog), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
}

// serverStartupFailure is the end of what the child printed, for a starter
// whose wait for readiness failed; empty when it printed nothing.
func serverStartupFailure(logDir string) string {
	file, err := os.Open(filepath.Join(logDir, serverStderrLog))
	if err != nil {
		return ""
	}
	defer file.Close()
	const tail = 2048
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	offset := info.Size() - tail
	if offset < 0 {
		offset = 0
	}
	data := make([]byte, info.Size()-offset)
	if _, err := file.ReadAt(data, offset); err != nil {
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

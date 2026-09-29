//go:build linux

package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

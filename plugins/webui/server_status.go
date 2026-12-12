package webui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

func (launcher *launcher) serverStatusPath() string {
	return filepath.Join(launcher.bootstrap.DataPath, webserver.StatusFile)
}

func (launcher *launcher) removeServerStatus() error {
	err := os.Remove(launcher.serverStatusPath())
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err := errors.Join(err, webserver.RemoveStartupAccess(launcher.bootstrap.DataPath)); err != nil {
		return fmt.Errorf("remove Web UI server status: %w", err)
	}
	return nil
}

// publishServerStatusLocked serializes the snapshot and replacement with
// code issuance and shutdown. It runs only while this launcher owns the lock.
func (launcher *launcher) publishServerStatusLocked() error {
	if launcher.startedAt.IsZero() {
		return nil
	}
	pairing := launcher.pairing
	status := webserver.Pairing{State: "code", Code: pairing.code, Until: pairing.codeExpiresAt.UTC()}
	switch {
	case pairing.failures >= pairingMaxFailures:
		status = webserver.Pairing{State: "locked", Until: pairing.windowEnd.UTC()}
	case pairing.code == "":
		status.State = "unavailable"
	}
	if status == launcher.publishedPairing {
		return nil
	}
	document := webserver.Document{
		FormatVersion: 1, PID: os.Getpid(), Listen: launcher.listen, Address: launcher.publicAddress,
		StartedAt: launcher.startedAt, Pairing: status,
	}
	if err := webserver.WriteStatus(launcher.bootstrap.DataPath, document); err != nil {
		return fmt.Errorf("write Web UI server status: %w", err)
	}
	launcher.publishedPairing = status
	return nil
}

// stopRequestLoop uses the same shutdown channel as a foreground stop. The
// generation keeps a crash's requests from affecting a new server.
func (launcher *launcher) stopRequestLoop(generation webserver.Generation) {
	defer close(launcher.stopRequestDone)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-launcher.stop:
			return
		case <-ticker.C:
			stop, err := webserver.ConsumeStop(launcher.bootstrap.DataPath, generation)
			if err != nil {
				launcher.notice("Read Web UI stop request: %v", err)
			}
			if stop {
				launcher.requestStop()
				return
			}
		}
	}
}

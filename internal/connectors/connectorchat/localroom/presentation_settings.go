package localroom

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

// OperationSettingsBound marks that Room records the exact serving
// generation's settings into connectorchat's operation context.
func (*Room) OperationSettingsBound() {}

// PresentationSettings returns the settings the current session was served: its
// bootstrap snapshot, replaced when config.changed refreshes it. Foreground
// callers first admit recovery through the connection actor, just as their
// room operation does. Passive reads never request recovery.
func (room *Room) PresentationSettings(ctx context.Context) (settings.Settings, error) {
	if err := ctx.Err(); err != nil {
		return settings.Settings{}, err
	}
	if connectorchat.IsPassive(ctx) {
		current := room.currentSession()
		return current.settings.Values.Settings(settings.Defaults().DormantProbeIntervalMS), current.settings.Validate()
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		if err := room.awaitConnected(wait); err != nil {
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				return settings.Settings{}, errRoomUnreachable
			}
			return settings.Settings{}, err
		}
		room.mu.RLock()
		current := room.session
		connected := !room.closed && room.connectionState == connectionConnected && room.connected && current.handle != ""
		room.mu.RUnlock()
		if connected {
			return current.settings.Values.Settings(settings.Defaults().DormantProbeIntervalMS), current.settings.Validate()
		}
		// Retirement may have won the lock after awaitConnected returned.
		// Stay within the same foreground budget and read only a live session.
	}
}

// CommitReadySettings is the readiness linearization point for an adapter
// attachment. It returns the immutable settings from the session current at
// this operation, under the same lock that excludes a replacement commit.
func (room *Room) CommitReadySettings(ctx context.Context) (settings.Settings, error) {
	if err := ctx.Err(); err != nil {
		return settings.Settings{}, err
	}
	room.mu.RLock()
	defer room.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return settings.Settings{}, err
	}
	if room.closed {
		if room.terminal != nil {
			return settings.Settings{}, fmt.Errorf("%w: %w", errClosed, room.terminal)
		}
		return settings.Settings{}, errClosed
	}
	if !room.connected || room.session.client == nil || room.session.handle == "" {
		return settings.Settings{}, errors.New("Teamup agent session is disconnected")
	}
	if err := room.session.settings.Validate(); err != nil {
		return settings.Settings{}, err
	}
	return room.session.settings.Values.Settings(settings.Defaults().DormantProbeIntervalMS), nil
}

// deliverySettings copies the validated current session's policy; the actor
// is its only delivery reader and never reads configuration files.
func (room *Room) deliverySettings() settings.Settings {
	current := room.currentSession()
	return current.settings.Values.Settings(settings.Defaults().DormantProbeIntervalMS)
}

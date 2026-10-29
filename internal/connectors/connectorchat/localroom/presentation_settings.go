package localroom

import (
	"context"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/settings"
)

// OperationSettingsBound marks that Room records the exact serving
// generation's settings into connectorchat's operation context.
func (*Room) OperationSettingsBound() {}

// PresentationSettings returns the settings the current session was served: its
// bootstrap snapshot, replaced when config.changed refreshes it. It makes no
// request, starts no server and reads no file.
func (room *Room) PresentationSettings(ctx context.Context) (settings.Settings, error) {
	if err := ctx.Err(); err != nil {
		return settings.Settings{}, err
	}
	current := room.currentSession()
	return current.settings.Values.Settings(settings.Defaults().DormantProbeIntervalMS), current.settings.Validate()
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

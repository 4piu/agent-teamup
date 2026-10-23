package localroom

import (
	"context"
	"github.com/4piu/agent-teamup/internal/settings"
)

// OperationSettingsBound marks that Room records the exact serving
// generation's settings into connectorchat's operation context.
func (*Room) OperationSettingsBound() {}

// PresentationSettings reads the policy of this room's project, without
// starting the server or acquiring an activity hold.
func (room *Room) PresentationSettings(ctx context.Context) (settings.Settings, error) {
	if err := ctx.Err(); err != nil {
		return settings.Settings{}, err
	}
	current := room.currentSession()
	return current.settings.Values.Settings(settings.Defaults().DormantProbeIntervalMS), current.settings.Validate()
}

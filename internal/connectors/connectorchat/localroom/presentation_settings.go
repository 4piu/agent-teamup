package localroom

import (
	"context"

	"github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/settings"
)

// PresentationSettings reads the policy of this room's project, without
// starting the server or acquiring an activity hold.
func (room *Room) PresentationSettings(ctx context.Context) (settings.Settings, error) {
	return runtime.ProjectSettings(ctx, room.options.ProjectRoot)
}

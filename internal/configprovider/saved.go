package configprovider

import (
	"github.com/4piu/agent-teamup/internal/settings"
	"path/filepath"
)

// SavedSettings is the read-only policy for stopped-room maintenance and diagnostics.
// Missing or invalid settings select defaults; no configuration is created.
func SavedSettings(projectRoot string) settings.Settings {
	state, problems := Check(filepath.Join(projectRoot, ".teamup", "config"), nil)
	for _, problem := range problems {
		if problem.File == "settings.json" || problem.File == "." {
			return settings.Defaults()
		}
	}
	return state.Room.Settings
}

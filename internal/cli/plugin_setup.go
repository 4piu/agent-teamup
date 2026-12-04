package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
)

func firstPartyActiveDirectory(pluginID string) (string, error) {
	if err := plugins.ValidatePluginID(pluginID); err != nil {
		return "", err
	}
	selected, err := project.Discover(context.Background(), ".")
	if err != nil {
		return "", err
	}
	registry, err := currentProjectRegistry()
	if err != nil {
		return "", err
	}
	if _, err := registry.Get(context.Background(), pluginID); err != nil {
		return "", err
	}
	return filepath.Join(selected.Root, ".teamup", "plugin-config", pluginID, "active"), nil
}

func runFirstPartyConfigure(pluginID string, jsonOutput bool, stdin io.Reader, stdout, stderr io.Writer) int {
	active, err := firstPartyActiveDirectory(pluginID)
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "project_unavailable", "the project is unavailable", "locate plugin settings", err)
	}
	if jsonOutput {
		return writePluginJSON(stdout, stderr, "plugin.configure", map[string]any{"plugin_id": pluginID, "changed": false, "setup_required": true, "active_directory": active})
	}
	_, _ = fmt.Fprintf(stdout, "No guided setup is available for %s. Follow the plugin's setup instructions and place its settings under %s.\n", pluginID, active)
	return ExitOK
}

// Command validate-plugin-release-manifest applies Teamup's complete plugin
// manifest validator to one staged release bundle and asserts its immutable
// release identity. It is release tooling, not a shipped Teamup command.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/plugins"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "validate-plugin-release-manifest: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 5 {
		return errors.New("usage: MANIFEST PLUGIN_ID COMPONENT_KIND PLUGIN_VERSION EXECUTABLE")
	}
	manifestPath, pluginID, componentKind, pluginVersion, executableName := args[0], args[1], args[2], args[3], args[4]
	manifest, err := plugins.LoadManifest(manifestPath)
	if err != nil {
		return err
	}
	if manifest.PluginID != pluginID {
		return fmt.Errorf("plugin_id is %q, want %q", manifest.PluginID, pluginID)
	}
	if string(manifest.ComponentKind) != componentKind {
		return fmt.Errorf("component_kind is %q, want %q", manifest.ComponentKind, componentKind)
	}
	if manifest.PluginVersion != pluginVersion {
		return fmt.Errorf("plugin_version is %q, want %q", manifest.PluginVersion, pluginVersion)
	}
	if manifest.Protocol.Min != plugins.PluginProtocolVersion || manifest.Protocol.Max != plugins.PluginProtocolVersion {
		return fmt.Errorf("protocol range is %d..%d, want %d..%d",
			manifest.Protocol.Min, manifest.Protocol.Max, plugins.PluginProtocolVersion, plugins.PluginProtocolVersion)
	}
	expectedExecutable, err := filepath.Abs(filepath.Join(filepath.Dir(manifest.Path), executableName))
	if err != nil {
		return fmt.Errorf("resolve expected executable: %w", err)
	}
	expectedExecutable = filepath.Clean(expectedExecutable)
	if manifest.Entrypoint.Executable != expectedExecutable {
		return fmt.Errorf("entrypoint executable is %q, want %q", manifest.Entrypoint.Executable, expectedExecutable)
	}
	return nil
}

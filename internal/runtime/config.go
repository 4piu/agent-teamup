//go:build linux

// Package runtime implements the project-scoped local Teamup server lifecycle.
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/settings"
)

// projectConfig is the room's settings as the launcher and the command line
// see them while no server is involved. Every read goes through the
// configuration provider's loader; nothing here parses a file.
type projectConfig struct {
	OnDemand                 bool
	AgentsAfterServerRestart plugins.AgentsAfterServerRestart
	Settings                 *settings.Settings
	Room                     configprovider.Room
	Revision                 string
}

// ConfigProblems is a refused configuration folder: one line per problem.
type ConfigProblems []configprovider.Problem

func (p ConfigProblems) Error() string {
	lines := make([]string, len(p))
	for i, problem := range p {
		lines[i] = problem.String()
	}
	return strings.Join(lines, "\n")
}

func configFolder(configDir string) string { return filepath.Join(configDir, "config") }

func fromState(state configprovider.State) projectConfig {
	room := state.Room
	values := room.Settings
	return projectConfig{
		OnDemand:                 room.OnDemand,
		AgentsAfterServerRestart: plugins.AgentsAfterServerRestart(room.AgentsAfterServerRestart),
		Settings:                 &values,
		Room:                     room,
		Revision:                 state.Revision,
	}
}

// readConfig loads the folder strictly. Any problem is an error listing all
// of them.
func readConfig(configDir string) (projectConfig, error) {
	state, problems := configprovider.Check(configFolder(configDir), nil)
	if len(problems) > 0 {
		return projectConfig{}, ConfigProblems(problems)
	}
	return fromState(state), nil
}

// SavedConfig loads the saved configuration for `teamup config show` without
// starting or using a server. Problems come back beside a defaults state.
func SavedConfig(ctx context.Context, start string) (configprovider.State, []configprovider.Problem, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return configprovider.State{}, nil, err
	}
	state, problems := configprovider.Check(configFolder(resolved.paths.ConfigDir), nil)
	return state, problems, nil
}

// ConfigPath names the configuration folder of the project containing start.
func ConfigPath(ctx context.Context, start string) (string, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return "", err
	}
	return configFolder(resolved.paths.ConfigDir), nil
}

// ProjectPaths returns the local paths of the project containing start.
func ProjectPaths(ctx context.Context, start string) (localruntime.Paths, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return localruntime.Paths{}, err
	}
	return resolved.paths, nil
}

// WriteStoppedConfig validates and writes one section's values with the room
// stopped, through the provider's writer. The caller holds the lifecycle lock.
func WriteStoppedConfig(configDir, section string, values map[string]json.RawMessage) (configprovider.Change, error) {
	provider, problems := configprovider.Open(configFolder(configDir), configprovider.Options{})
	if len(problems) > 0 {
		return configprovider.Change{}, ConfigProblems(problems)
	}
	change, problems, err := provider.WriteSection(section, provider.Current().Revision, values)
	if len(problems) > 0 {
		return configprovider.Change{}, ConfigProblems(problems)
	}
	return change, err
}

// DormantProbeInterval reads the project's dormant probe interval. A dormant
// connector reads it each time it becomes dormant.
func DormantProbeInterval(start string) (time.Duration, error) {
	resolved, err := resolveLifecycle(context.Background(), start)
	if err != nil {
		return 0, err
	}
	return time.Duration(resolved.config.Settings.DormantProbeIntervalMS) * time.Millisecond, nil
}

// DormantProbeIntervalStatus also reports whether the saved folder could be
// loaded. Dormant connectors use that bit only to make the compiled-default
// fallback visible.
func DormantProbeIntervalStatus(start string) (time.Duration, bool, error) {
	resolved, err := resolveLifecycle(context.Background(), start)
	if err != nil {
		return 0, false, err
	}
	if resolved.lifecycleError != nil {
		return time.Duration(settings.Defaults().DormantProbeIntervalMS) * time.Millisecond, true, nil
	}
	return time.Duration(resolved.config.Settings.DormantProbeIntervalMS) * time.Millisecond, false, nil
}

// WakeRetryBounds reads the project's wake_retry_min_ms and wake_retry_max_ms.
func WakeRetryBounds(start string) (minimum, maximum time.Duration, err error) {
	resolved, err := resolve(context.Background(), start)
	if err != nil {
		return 0, 0, err
	}
	values := resolved.config.Settings
	return time.Duration(values.WakeRetryMinMS) * time.Millisecond, time.Duration(values.WakeRetryMaxMS) * time.Millisecond, nil
}

// setStoppedValue writes one settings.json key through the provider's
// writer, under the lifecycle lock, and returns the resulting configuration.
func setStoppedValue(ctx context.Context, start, key string, value any) (projectConfig, localruntime.Paths, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return projectConfig{}, localruntime.Paths{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return projectConfig{}, localruntime.Paths{}, err
	}
	defer lock.Release()
	encoded, err := json.Marshal(value)
	if err != nil {
		return projectConfig{}, localruntime.Paths{}, err
	}
	if _, err := WriteStoppedConfig(resolved.paths.ConfigDir, "settings", map[string]json.RawMessage{key: encoded}); err != nil {
		return projectConfig{}, localruntime.Paths{}, err
	}
	config, err := readConfig(resolved.paths.ConfigDir)
	return config, resolved.paths, err
}

// SetOnDemand writes on_demand while no server is running. The command line
// uses `teamup config set`; this is the same write for in-process callers.
func SetOnDemand(ctx context.Context, start string, enabled bool) (Status, error) {
	if _, _, err := setStoppedValue(ctx, start, "on_demand", enabled); err != nil {
		return Status{}, err
	}
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return Status{}, err
	}
	return statusUnlocked(resolved), nil
}

// SetDormantProbeInterval writes dormant_probe_interval_ms while no server is
// running.
func SetDormantProbeInterval(ctx context.Context, start string, interval time.Duration) (settings.Settings, error) {
	if interval%time.Millisecond != 0 {
		return settings.Settings{}, fmt.Errorf("dormant_probe_interval_ms must be a whole number of milliseconds")
	}
	config, _, err := setStoppedValue(ctx, start, "dormant_probe_interval_ms", interval.Milliseconds())
	if err != nil {
		return settings.Settings{}, err
	}
	return *config.Settings, nil
}

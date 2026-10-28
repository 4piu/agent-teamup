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
	"github.com/4piu/agent-teamup/internal/settings"
)

// projectConfig is the room's settings as the launcher and the command line
// see them while no server is involved. Every read goes through the
// configuration provider's loader; nothing here parses a file.
type projectConfig struct {
	OnDemand bool
	Settings *settings.Settings
	Room     configprovider.Room
	Revision string
	Problems []configprovider.Problem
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
		OnDemand: room.OnDemand,
		Settings: &values,
		Room:     room,
		Revision: state.Revision,
		Problems: state.Problems,
	}
}

// readConfig uses startup classification and retains warning diagnostics
// alongside valid values. Whole-settings failures return an error.
func readConfig(configDir string) (projectConfig, error) {
	state, problems := checkRoomConfig(configFolder(configDir))
	if fatal := configprovider.Refusals(problems); len(fatal) > 0 {
		return projectConfig{}, ConfigProblems(fatal)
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
	state, problems := checkRoomConfig(configFolder(resolved.paths.ConfigDir))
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
	provider, problems := configprovider.Open(configFolder(configDir), hostSchemaOptions(configFolder(configDir)))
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

// DormantProbeIntervalStatus also reports whether this setting fell back to
// its compiled default. Dormant connectors use that bit to make it visible.
func DormantProbeIntervalStatus(start string) (time.Duration, bool, error) {
	resolved, err := resolveLifecycle(context.Background(), start)
	if err != nil {
		return 0, false, err
	}
	if resolved.lifecycleError != nil {
		return time.Duration(settings.Defaults().DormantProbeIntervalMS) * time.Millisecond, true, nil
	}
	for _, problem := range resolved.config.Problems {
		if problem.File == "settings.json" && problem.Key == "dormant_probe_interval_ms" {
			return time.Duration(resolved.config.Settings.DormantProbeIntervalMS) * time.Millisecond, true, nil
		}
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

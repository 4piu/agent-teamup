//go:build linux

// Package runtime implements the project-scoped local Teamup server lifecycle.
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/settings"
)

const (
	configFormatVersion   = 1
	maxProjectConfigBytes = 16 << 10
)

type projectConfig struct {
	FormatVersion int  `json:"format_version"`
	OnDemand      bool `json:"on_demand"`
	// AgentsAfterServerRestart is empty when an existing sparse file does not
	// set it. Init materializes the default in every newly created config.
	AgentsAfterServerRestart plugins.AgentsAfterServerRestart
	*settings.Settings
	// A non-nil set records file presence independently of resolved defaults.
	// Nil with explicit Settings means a programmatic full-set selection.
	explicitSettings map[string]bool
}

type ProjectSettingsReader struct{ Path string }

func (r ProjectSettingsReader) ReadProjectSettings(context.Context) httpapi.SavedProjectSettings {
	state := httpapi.SavedProjectSettings{Lifecycle: map[string]any{"dormant_probe_interval_ms": nil, "on_demand": nil, "agents_after_server_restart": nil}}
	data, missing, err := readSafeConfigBytes(r.Path)
	if missing {
		defaults := settings.Defaults()
		snapshot, _ := settings.NewSnapshot(defaults)
		state.State, state.Revision, state.RoomValues = "missing", &snapshot.Revision, &snapshot.Values
		state.Lifecycle["dormant_probe_interval_ms"], state.Lifecycle["on_demand"], state.Lifecycle["agents_after_server_restart"] = defaults.DormantProbeIntervalMS, true, string(plugins.DefaultAgentsAfterServerRestart)
		return state
	}
	if err != nil {
		message := err.Error()
		state.State, state.Error = "unreadable", &message
		return state
	}
	state.Lifecycle, _ = decodeLifecycleProjection(data)
	config, err := decodeConfig(data)
	if err != nil {
		message := err.Error()
		state.State, state.Error = "invalid", &message
		return state
	}
	snapshot, err := settings.NewSnapshot(*config.Settings)
	if err != nil {
		message := err.Error()
		state.State, state.Error = "invalid", &message
		return state
	}
	state.State, state.Revision, state.RoomValues = "valid", &snapshot.Revision, &snapshot.Values
	state.Lifecycle["dormant_probe_interval_ms"], state.Lifecycle["on_demand"], state.Lifecycle["agents_after_server_restart"] = config.Settings.DormantProbeIntervalMS, config.OnDemand, string(config.agentsAfterServerRestart())
	return state
}

func decodeLifecycleProjection(data []byte) (map[string]any, error) {
	result := map[string]any{"dormant_probe_interval_ms": nil, "on_demand": nil, "agents_after_server_restart": nil}
	fields, err := rawObject(data)
	if err != nil {
		return result, err
	}
	defaults := settings.Defaults()
	if raw, ok := fields["dormant_probe_interval_ms"]; !ok {
		result["dormant_probe_interval_ms"] = defaults.DormantProbeIntervalMS
	} else {
		var value int64
		if json.Unmarshal(raw, &value) == nil {
			candidate := defaults
			candidate.DormantProbeIntervalMS = value
			if candidate.Validate() == nil {
				result["dormant_probe_interval_ms"] = value
			}
		}
	}
	if raw, ok := fields["on_demand"]; ok {
		var value bool
		if json.Unmarshal(raw, &value) == nil {
			result["on_demand"] = value
		}
	}
	if raw, ok := fields["agents_after_server_restart"]; !ok {
		result["agents_after_server_restart"] = string(plugins.DefaultAgentsAfterServerRestart)
	} else {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			if parsed, parseErr := plugins.ParseAgentsAfterServerRestart(value); parseErr == nil {
				result["agents_after_server_restart"] = string(parsed)
			}
		}
	}
	return result, nil
}

func readConfig(path string) (projectConfig, error) {
	defaults := settings.Defaults()
	fallback := projectConfig{FormatVersion: configFormatVersion, OnDemand: true, Settings: &defaults, explicitSettings: map[string]bool{}}
	data, missing, err := readSafeConfigBytes(path)
	if err != nil {
		return projectConfig{}, err
	}
	if missing {
		return fallback, nil
	}
	return decodeConfig(data)
}

func readSafeConfigBytes(path string) ([]byte, bool, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ENOENT) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("open project config: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil, false, err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0o077 != 0 || stat.Size > maxProjectConfigBytes {
		return nil, false, errors.New("unsafe project config metadata")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxProjectConfigBytes+1))
	if err != nil || len(data) > maxProjectConfigBytes {
		return nil, false, errors.New("invalid project config size")
	}
	return data, false, nil
}

func decodeConfig(data []byte) (projectConfig, error) {
	defaults := settings.Defaults()
	config := projectConfig{Settings: &defaults, explicitSettings: map[string]bool{}}
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return projectConfig{}, err
	}
	if delimiter, ok := opening.(json.Delim); !ok || delimiter != '{' {
		return projectConfig{}, errors.New("project config must be an object")
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return projectConfig{}, err
		}
		name, ok := token.(string)
		if !ok || seen[name] {
			return projectConfig{}, errors.New("invalid or duplicate project config field")
		}
		seen[name] = true
		switch name {
		case "format_version":
			err = decoder.Decode(&config.FormatVersion)
		case "on_demand":
			err = decoder.Decode(&config.OnDemand)
		case "agents_after_server_restart":
			var value *string
			if err = decoder.Decode(&value); err == nil {
				if value == nil {
					return projectConfig{}, errors.New("agents_after_server_restart must be off, last_state or on")
				}
				config.AgentsAfterServerRestart, err = plugins.ParseAgentsAfterServerRestart(*value)
			}
		default:
			if replacement, removed := removedSettings[name]; removed {
				return projectConfig{}, fmt.Errorf("project config field %q was removed; %s", name, replacement)
			}
			target := settingField(config.Settings, name)
			if target == nil {
				return projectConfig{}, fmt.Errorf("unknown project config field %q", name)
			}
			config.explicitSettings[name] = true
			var value *int64
			err = decoder.Decode(&value)
			if err == nil {
				if value == nil {
					return projectConfig{}, fmt.Errorf("%s must be an integer", name)
				}
				*target = *value
			}
		}
		if err != nil {
			return projectConfig{}, err
		}
	}
	if _, err := decoder.Token(); err != nil {
		return projectConfig{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return projectConfig{}, errors.New("trailing project config data")
	}
	if !seen["format_version"] || !seen["on_demand"] || config.FormatVersion != configFormatVersion {
		return projectConfig{}, errors.New("invalid project config version or fields")
	}
	if err := config.Settings.Validate(); err != nil {
		return projectConfig{}, err
	}
	return config, nil
}

// agentsAfterServerRestart is the effective setting: the file's value, or
// the default when the file does not set it.
func (config projectConfig) agentsAfterServerRestart() plugins.AgentsAfterServerRestart {
	if config.AgentsAfterServerRestart == "" {
		return plugins.DefaultAgentsAfterServerRestart
	}
	return config.AgentsAfterServerRestart
}

// agentsAfterServerRestartReader reads the setting from the project config
// at each call, so a stop is classified by the value in effect then.
func agentsAfterServerRestartReader(path string) func() (plugins.AgentsAfterServerRestart, error) {
	return func() (plugins.AgentsAfterServerRestart, error) {
		return readAgentsAfterServerRestart(path)
	}
}

func readAgentsAfterServerRestart(path string) (plugins.AgentsAfterServerRestart, error) {
	data, missing, err := readSafeConfigBytes(path)
	if err != nil || missing {
		if missing {
			return plugins.DefaultAgentsAfterServerRestart, nil
		}
		return "", err
	}
	fields, err := rawObject(data)
	if err != nil {
		return "", err
	}
	raw, ok := fields["agents_after_server_restart"]
	if !ok {
		return plugins.DefaultAgentsAfterServerRestart, nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", errors.New("agents_after_server_restart must be off, last_state or on")
	}
	return plugins.ParseAgentsAfterServerRestart(value)
}

// removedSettings names each retired project config key with what replaces
// it, so an old config is refused with a usable message instead of a bare
// unknown field.
var removedSettings = map[string]string{
	"wake_reminder_interval_ms":   "there is no periodic reminder wake any more; delete the key",
	"wake_coalesce_ms":            "replaced by normal_delay_ms, amend_ms and max_amendments",
	"low_wake_after_ms":           "replaced by low_delay_ms (-1 means never)",
	"watch_inline_observation_ms": "nothing used this setting; delete the key",
	"watch_decision_deadline_ms":  "nothing used this setting; delete the key",
	"jobs_running_per_owner":      "nothing used this setting; delete the key",
	"jobs_running_per_room":       "nothing used this setting; delete the key",
	"notice_budget_per_owner":     "nothing used this setting; delete the key",
	"job_retention_hours":         "nothing used this setting; delete the key",
	"recovery_backoff_min_ms":     "nothing used this setting; delete the key",
	"recovery_backoff_max_ms":     "nothing used this setting; delete the key",
	"operation_queue_capacity":    "nothing used this setting; delete the key",
}

// Keep the strict decoder's field allowlist explicit; these are project policy,
// not permission to configure identity, fencing or native protocol limits.
func settingField(s *settings.Settings, name string) *int64 {
	switch name {
	case "wake_retry_min_ms":
		return &s.WakeRetryMinMS
	case "wake_retry_max_ms":
		return &s.WakeRetryMaxMS
	case "idle_timeout_ms":
		return &s.IdleTimeoutMS
	case "dormant_probe_interval_ms":
		return &s.DormantProbeIntervalMS
	case "max_message_bytes":
		return &s.MaxMessageBytes
	case "max_tool_result_bytes":
		return &s.MaxToolResultBytes
	case "wake_inbox_bytes":
		return &s.WakeInboxBytes
	case "excerpt_bytes":
		return &s.ExcerptBytes
	case "max_attachment_bytes":
		return &s.MaxAttachmentBytes
	case "max_message_attachments":
		return &s.MaxMessageAttachments
	case "normal_delay_ms":
		return &s.NormalDelayMS
	case "low_delay_ms":
		return &s.LowDelayMS
	case "amend_ms":
		return &s.AmendMS
	case "max_amendments":
		return &s.MaxAmendments
	case "service_change_rate_per_s":
		return &s.ServiceChangeRatePerS
	case "service_change_burst":
		return &s.ServiceChangeBurst
	case "event_batch_window_ms":
		return &s.EventBatchWindowMS
	case "reply_grace_ms":
		return &s.ReplyGraceMS
	default:
		return nil
	}
}

func writeConfig(path string, config projectConfig) error {
	if config.FormatVersion != configFormatVersion {
		return errors.New("invalid project config format version")
	}
	selected, err := settings.Resolve(config.Settings)
	if err != nil {
		return err
	}
	if err := ensurePrivateTree(filepath.Dir(path)); err != nil {
		return err
	}
	document := map[string]any{
		"format_version": config.FormatVersion,
		"on_demand":      config.OnDemand,
	}
	if config.AgentsAfterServerRestart != "" {
		if _, err := plugins.ParseAgentsAfterServerRestart(string(config.AgentsAfterServerRestart)); err != nil {
			return err
		}
		document["agents_after_server_restart"] = config.AgentsAfterServerRestart
	}
	// Do not freeze resolved defaults into an old file when changing an
	// unrelated preference. An explicit value equal to today's default is
	// still an override and must survive.
	allExplicit := config.Settings != nil && config.explicitSettings == nil
	if allExplicit || len(config.explicitSettings) != 0 {
		encoded, err := json.Marshal(selected)
		if err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			return err
		}
		for name, value := range fields {
			if allExplicit || config.explicitSettings[name] {
				document[name] = value
			}
		}
	}
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxProjectConfigBytes {
		return errors.New("project config exceeds maximum size")
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".config.json.tmp-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func ensurePrivateTree(projectDirectory string) error {
	info, err := os.Lstat(projectDirectory)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("unsafe private project directory %q", projectDirectory)
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// WakeRetryBounds reads the project's wake_retry_min_ms and wake_retry_max_ms. A connector reads them each time it
// computes a retry delay, so a changed setting applies to the next delay.
func WakeRetryBounds(start string) (minimum, maximum time.Duration, err error) {
	resolved, err := resolve(context.Background(), start)
	if err != nil {
		return 0, 0, err
	}
	values := resolved.config.Settings
	return time.Duration(values.WakeRetryMinMS) * time.Millisecond, time.Duration(values.WakeRetryMaxMS) * time.Millisecond, nil
}

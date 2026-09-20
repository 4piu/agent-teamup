//go:build linux

package runtime

import (
	"context"
	"path/filepath"
	"sort"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
)

// AgentAdapterConfiguration reports a project authorization change. A running
// server intentionally keeps its frozen policy until the next restart.
type AgentAdapterConfiguration struct {
	ProjectID       string `json:"project_id"`
	Changed         bool   `json:"changed"`
	RestartRequired bool   `json:"restart_required"`
}

// ConfigureAgentAdapter adds or removes one exact, non-secret connector
// authorization from the current project config.
func ConfigureAgentAdapter(ctx context.Context, start string, permission httpapi.AgentAdapterPermission, enabled bool) (AgentAdapterConfiguration, error) {
	resolved, err := resolve(ctx, start)
	if err != nil {
		return AgentAdapterConfiguration{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return AgentAdapterConfiguration{}, err
	}
	defer lock.Release()
	configPath := filepath.Join(resolved.paths.ConfigDir, "config.json")
	resolved.config, err = readConfig(configPath)
	if err != nil {
		return AgentAdapterConfiguration{}, err
	}
	if _, err := httpapi.NewAgentBootstrapAllowlist([]httpapi.AgentAdapterPermission{permission}); err != nil {
		return AgentAdapterConfiguration{}, err
	}

	changed := false
	index := -1
	for current, entry := range resolved.config.AgentAdapters {
		if entry == permission {
			index = current
			break
		}
	}
	if enabled && index == -1 {
		resolved.config.AgentAdapters = append(resolved.config.AgentAdapters, permission)
		sort.Slice(resolved.config.AgentAdapters, func(left, right int) bool {
			a, b := resolved.config.AgentAdapters[left], resolved.config.AgentAdapters[right]
			if a.AdapterID != b.AdapterID {
				return a.AdapterID < b.AdapterID
			}
			if a.AdapterVersion != b.AdapterVersion {
				return a.AdapterVersion < b.AdapterVersion
			}
			return a.SubjectNamespace < b.SubjectNamespace
		})
		changed = true
	}
	if !enabled && index != -1 {
		resolved.config.AgentAdapters = append(resolved.config.AgentAdapters[:index], resolved.config.AgentAdapters[index+1:]...)
		changed = true
	}
	if changed {
		if err := writeConfig(configPath, resolved.config); err != nil {
			return AgentAdapterConfiguration{}, err
		}
	}
	status, err := inspectLocked(ctx, resolved, false)
	if err != nil {
		return AgentAdapterConfiguration{}, err
	}
	restart := changed && status.State != "not_running" && status.State != "stale"
	return AgentAdapterConfiguration{ProjectID: resolved.project.Binding.ProjectID, Changed: changed, RestartRequired: restart}, nil
}

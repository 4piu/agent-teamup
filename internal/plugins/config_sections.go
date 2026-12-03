package plugins

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
)

// SessionManagerPluginID is the one plugin that reads the worker templates.
const SessionManagerPluginID = "teamup.session-manager"

// PluginConfig is the configuration a plugin is handed: the room's current
// configuration revision and only the sections that plugin uses. A zero value
// means the room has no configuration source to offer.
type PluginConfig struct {
	Revision string                     `json:"revision"`
	Sections map[string]json.RawMessage `json:"sections"`
	// Sequence is the room's durable event sequence read just before the
	// configuration: a service that streams events after it misses no change.
	Sequence int64 `json:"sequence"`
}

// ConfigPlugins names the plugins whose own sections a change touched:
// "templates" is the session manager's, "plugins/<id>" is that plugin's.
func ConfigPlugins(sections []string) []string {
	seen := map[string]bool{}
	for _, section := range sections {
		switch {
		case section == "templates" || section == "limit_resume":
			seen[SessionManagerPluginID] = true
		case strings.HasPrefix(section, "plugins/"):
			seen[strings.TrimPrefix(section, "plugins/")] = true
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// ConfigTargets returns the service IDs of the enabled plugins a change
// touched. Each is sent its own config.changed; no other service hears of it.
func (repository *ProjectRepository) ConfigTargets(ctx context.Context, sections []string) []string {
	var targets []string
	for _, id := range ConfigPlugins(sections) {
		enablement, err := repository.Get(ctx, id)
		if err == nil && enablement.Enabled && enablement.ServiceID != "" {
			targets = append(targets, enablement.ServiceID)
		}
	}
	return targets
}

// Sections filters the configuration files down to what one plugin uses:
// "plugin" is its own file, and "templates" goes to the session manager only.
// Absent files produce no section.
func Sections(pluginID string, templates, own []byte) map[string]json.RawMessage {
	sections := map[string]json.RawMessage{}
	if len(own) > 0 {
		sections["plugin"] = append(json.RawMessage(nil), own...)
	}
	if pluginID == SessionManagerPluginID && len(templates) > 0 {
		sections["templates"] = append(json.RawMessage(nil), templates...)
	}
	return sections
}

// config returns the plugin's current configuration, or nil when the room has
// none to offer.
func (repository *ProjectRepository) config(pluginID string) *PluginConfig {
	if repository.pluginConfig == nil {
		return nil
	}
	// The sequence is read first, so an event committed after it is on the
	// stream the service opens from it.
	var head int64
	_ = repository.store.DB().QueryRow("SELECT COALESCE(MAX(sequence),0) FROM durable_events").Scan(&head)
	current := repository.pluginConfig(pluginID)
	if current.Revision == "" {
		return nil
	}
	current.Sequence = head
	if current.Sections == nil {
		current.Sections = map[string]json.RawMessage{}
	}
	return &current
}

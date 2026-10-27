package plugins

import "encoding/json"

// SessionManagerPluginID is the one plugin that reads the worker templates.
const SessionManagerPluginID = "teamup.session-manager"

// PluginConfig is the configuration a plugin is handed: the room's current
// configuration revision and only the sections that plugin uses. A zero value
// means the room has no configuration source to offer.
type PluginConfig struct {
	Revision string                     `json:"revision"`
	Sections map[string]json.RawMessage `json:"sections"`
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
	current := repository.pluginConfig(pluginID)
	if current.Revision == "" {
		return nil
	}
	if current.Sections == nil {
		current.Sections = map[string]json.RawMessage{}
	}
	return &current
}

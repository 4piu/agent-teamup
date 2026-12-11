package main

import (
	"strings"

	"github.com/4piu/agent-teamup/internal/plugins"
	tea "github.com/charmbracelet/bubbletea"
)

func readTUIPluginList(executable, dir string, snapshot *tuiSnapshot) {
	var registered struct{ Plugins []plugins.Registration }
	snapshot.pluginsErr = tuiRead(executable, dir, &registered, "plugin", "list", "--json")
	if snapshot.pluginsErr != nil {
		return
	}
	for _, registration := range registered.Plugins {
		plugin := plugins.PluginStatus{
			PluginID: registration.PluginID, ObservedVersion: registration.ObservedVersion,
			SourceKind: registration.SourceKind,
		}
		if manifest, err := plugins.LoadManifest(registration.ManifestPath); err == nil {
			plugin.DisplayName = manifest.DisplayName
		}
		snapshot.plugins = append(snapshot.plugins, plugin)
	}
}

func readTUIPluginStatus(executable, dir string, snapshot *tuiSnapshot) {
	if snapshot.room.State != "running" || len(snapshot.plugins) == 0 {
		return
	}
	var status struct{ Plugins []plugins.PluginStatus }
	snapshot.pluginStatusErr = tuiRead(executable, dir, &status, "plugin", "status", "--json")
	if snapshot.pluginStatusErr != nil {
		if tuiRoomStopped(dir) {
			snapshot.pluginStatusErr = nil
			snapshot.room.State = "not_running"
		}
		return
	}
	byID := make(map[string]plugins.PluginStatus, len(status.Plugins))
	for _, plugin := range status.Plugins {
		byID[plugin.PluginID] = plugin
	}
	for i, registered := range snapshot.plugins {
		plugin, ok := byID[registered.PluginID]
		if !ok {
			continue
		}
		plugin.ObservedVersion = registered.ObservedVersion
		plugin.SourceKind = registered.SourceKind
		if plugin.DisplayName == "" {
			plugin.DisplayName = registered.DisplayName
		}
		snapshot.plugins[i] = plugin
	}
}

func readTUIPlugins(executable, dir string, snapshot *tuiSnapshot) {
	readTUIPluginList(executable, dir, snapshot)
	readTUIPluginStatus(executable, dir, snapshot)
}

func (m *tuiModel) pluginRows() []tuiRow {
	if m.firstReads&tuiReadPlugins != 0 {
		return []tuiRow{tuiPendingRow("plugins-pending", "")}
	}
	if m.data.pluginsErr != nil {
		return tuiReadFailure("plugins", m.data.pluginsErr)
	}
	var rows []tuiRow
	for _, plugin := range m.data.plugins {
		name := plugin.DisplayName
		switch plugin.PluginID {
		case plugins.SessionManagerPluginID:
			name = "Agent manager"
		case "teamup.webui":
			name = "Web UI"
		}
		if name == "" {
			name = plugin.PluginID
		}
		on, verb, result := "Off", "enable", "on"
		if plugin.Enabled {
			on, verb, result = "On", "disable", "off"
		}
		row := tuiRow{id: plugin.PluginID, name: name, value: on + "  " + plugin.ObservedVersion, meaning: "Turn this plugin on or off."}
		row.enter = func() tea.Cmd {
			args := []string{"plugin", verb, plugin.PluginID}
			if plugin.Enabled && plugin.PluginID == plugins.SessionManagerPluginID {
				return m.confirm("Turn off the Agent manager? Its agents stop until you turn it on again.", func() tea.Cmd {
					return m.invoke("Turn off "+name, name+" turned off.", append(args, "--yes")...)
				})
			}
			return m.invoke("Turn "+result+" "+name, name+" turned "+result+".", args...)
		}
		switch {
		case m.firstReads&tuiReadPluginStatus != 0:
			row.value, row.enter = "…  "+plugin.ObservedVersion, nil
		case m.data.pluginStatusErr != nil:
			row.value = tuiReadFailure("plugin status", m.data.pluginStatusErr)[0].value + "  " + plugin.ObservedVersion
			row.enter = nil
		case m.roomState() != "running":
			row.value = "—  " + plugin.ObservedVersion
			row.disabled = "Start the room first."
		}
		if plugin.SourceKind == "dir" {
			row.value += "  Built from source"
		} else {
			for _, update := range m.data.room.Updates {
				if update.Part != plugin.PluginID {
					continue
				}
				pkg := strings.TrimPrefix(plugin.PluginID, "teamup.")
				if pkg != "webui" && pkg != "session-manager" {
					continue
				}
				row.alternateLabel = "update to " + update.Newest + " ▸"
				row.alternate = func() tea.Cmd {
					return m.invoke("Update "+name, name+" updated to "+update.Newest+".", "install", pkg+"@"+update.Newest)
				}
				break
			}
		}
		rows = append(rows, row)
	}
	return rows
}

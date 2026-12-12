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
			SourceKind: registration.SourceKind, ComponentKind: registration.ComponentKind,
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
		plugin.ComponentKind = registered.ComponentKind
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

func tuiPluginName(plugin plugins.PluginStatus) string {
	switch plugin.PluginID {
	case plugins.SessionManagerPluginID:
		return "Agent manager"
	case "teamup.webui":
		return "Web UI"
	}
	if plugin.DisplayName != "" {
		return plugin.DisplayName
	}
	return plugin.PluginID
}

func (m *tuiModel) currentPlugin() *plugins.PluginStatus {
	for i, plugin := range m.data.plugins {
		if plugin.PluginID == m.pluginID {
			return &m.data.plugins[i]
		}
	}
	return nil
}

func (m *tuiModel) pluginWords(plugin plugins.PluginStatus) string {
	address := ""
	if plugin.ComponentKind == plugins.ComponentClient {
		if plugin.PluginID == "teamup.webui" {
			if m.firstReads&tuiReadWeb != 0 {
				return "…"
			}
			if m.data.webErr != nil {
				return "Couldn't read web page server status: " + tuiReason(m.data.webErr.Error(), m.data.webErr)
			}
			if m.data.web.State == "running" {
				address = m.data.web.Address
			}
		}
	} else {
		switch {
		case m.roomState() == "pending" || m.firstReads&tuiReadPluginStatus != 0:
			return "…"
		case m.roomState() != "running":
			return "—"
		}
	}
	return plugins.PluginStateWords(plugin, address)
}

func (m *tuiModel) pluginRows() []tuiRow {
	if m.firstReads&tuiReadPlugins != 0 {
		return []tuiRow{tuiPendingRow("plugins-pending", "")}
	}
	if plugin := m.currentPlugin(); plugin != nil {
		return m.pluginDetail(*plugin)
	}
	var rows []tuiRow
	for _, plugin := range m.data.plugins {
		name := tuiPluginName(plugin)
		version := plugin.ObservedVersion
		if version == "" {
			version = "none"
		}
		words := m.pluginWords(plugin)
		row := tuiRow{id: plugin.PluginID, name: name, value: words + "  " + version}
		if words == "…" {
			rows = append(rows, row)
			continue
		}
		row.enter = func() tea.Cmd {
			m.selected[pluginsTab] = plugin.PluginID
			m.pluginID, m.pluginRow = plugin.PluginID, ""
			return nil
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

func (m *tuiModel) pluginDetail(plugin plugins.PluginStatus) []tuiRow {
	state := tuiRow{id: "state", name: "State", value: m.pluginWords(plugin)}
	running := m.roomState() == "running"
	if running && m.firstReads&tuiReadPluginStatus == 0 && plugins.PluginStoppedAfterProblem(plugin) {
		state.meaning = "It stopped after a problem. Restart it to try again; Diagnostics has the details."
	}
	rows := []tuiRow{state}
	switch {
	case plugin.ComponentKind != plugins.ComponentClient:
		rows = append(rows, m.pluginEnableRow(plugin))
		switch {
		case m.roomState() == "pending" || m.firstReads&tuiReadPluginStatus != 0:
		case !running || plugin.Enabled:
			rows = append(rows, m.pluginRestartRow(plugin, running))
		}
	case plugin.PluginID == "teamup.webui":
		row := m.webServerRow(m.data.web, "The web page runs while this computer's server runs. Settings changes apply at its next start.")
		if m.data.webErr != nil {
			row.value, row.suffix, row.enter = "—", "", nil
		}
		rows = append(rows, row)
	}
	return append(rows, m.pluginSettingRows(plugin.PluginID)...)
}

func (m *tuiModel) pluginEnableRow(plugin plugins.PluginStatus) tuiRow {
	row := tuiRow{id: "enabled", name: "Enabled", action: true,
		meaning: "Enabled: the room starts it now and after every restart. Disabled: it stays stopped until you enable it."}
	switch {
	case m.roomState() == "pending" || m.firstReads&tuiReadPluginStatus != 0:
		row.value = "…"
	case m.roomState() != "running":
		row.disabled = "Start the room first."
	default:
		name := tuiPluginName(plugin)
		row.suffix = "[Enable]"
		row.enter = func() tea.Cmd {
			return m.invoke("Enable "+name, name+" enabled.", "plugin", "enable", plugin.PluginID)
		}
		if plugin.Enabled {
			row.suffix = "[Disable]"
			row.enter = func() tea.Cmd {
				if plugin.PluginID == plugins.SessionManagerPluginID {
					return m.confirm("Disable the Agent manager? Its agents stop until you enable it again.", func() tea.Cmd {
						return m.invoke("Disable "+name, name+" disabled.", "plugin", "disable", plugin.PluginID, "--yes")
					})
				}
				return m.invoke("Disable "+name, name+" disabled.", "plugin", "disable", plugin.PluginID)
			}
		}
	}
	return row
}

func (m *tuiModel) pluginRestartRow(plugin plugins.PluginStatus, running bool) tuiRow {
	row := tuiRow{id: "restart", name: "Restart ▸", action: true, meaning: "Stops it and starts it again, to apply an update or settings."}
	if !running {
		row.disabled = "Start the room first."
		return row
	}
	row.enter = func() tea.Cmd {
		name := tuiPluginName(plugin)
		restart := func() tea.Cmd {
			return m.invoke("Restart "+name, name+" restarted.", "plugin", "restart", plugin.PluginID)
		}
		if plugin.PluginID == plugins.SessionManagerPluginID {
			return m.confirm("Restart the Agent manager? Every managed agent stops and starts again; work in progress is interrupted.", restart)
		}
		return restart()
	}
	return row
}

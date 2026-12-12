package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"runtime"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	tea "github.com/charmbracelet/bubbletea"
)

func (m *tuiModel) roomState() string {
	if m.firstReads&tuiReadRoom != 0 {
		return "pending"
	}
	if m.cancel != nil && len(m.command.args) == 1 {
		switch m.command.args[0] {
		case "start":
			return "starting"
		case "stop":
			return "stopping"
		}
	}
	if m.data.roomErr != nil {
		return ""
	}
	if m.data.room.State != "" {
		return m.data.room.State
	}
	return m.status.Server
}

func tuiState(state string) (string, string) {
	switch state {
	case "pending":
		return "…", ""
	case "running":
		return "● Running", "32"
	case "stopped", "not_running":
		return "○ Stopped", "33"
	case "starting":
		return "◌ Starting…", "33"
	case "stopping":
		return "◌ Stopping…", "33"
	default:
		return "? Can't tell if the room is running", ""
	}
}

func tuiHideBrowser() bool {
	return os.Getenv("SSH_CONNECTION") != "" &&
		(runtime.GOOS != "linux" || (os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == ""))
}

func (m *tuiModel) roomRows() []tuiRow {
	state, colour := tuiState(m.roomState())
	running := m.roomState() == "running"
	room := tuiRow{id: "room", name: "Room", value: state, colour: colour, meaning: "Start or stop the room."}
	switch m.roomState() {
	case "running":
		room.suffix = "  [Stop]"
		room.enter = func() tea.Cmd { return m.invoke("Stop the room", "Room stopped.", "stop") }
	case "stopped", "not_running":
		room.suffix = "  [Start]"
		room.enter = func() tea.Cmd { return m.invoke("Start the room", "Room started.", "start") }
	}

	web := m.data.web
	webRow := m.webServerRow(web, "Start or stop the web page server.")
	listen := tuiRow{id: "listen", name: "Listening on", value: web.Listen}
	address := tuiRow{id: "address", name: "Address", value: web.Address, meaning: "Open the page at this address."}
	if web.State == "running" && len(web.Addresses) > 1 {
		address.continuation = web.Addresses[1:]
		address.meaning = "Open the page at one of these addresses. The first works on this computer, the others from another machine."
	}
	pair := tuiRow{id: "pairing", name: "Pairing code", value: tuiPairing(web.Pairing, time.Now()), meaning: "Enter this code to pair a browser with the room."}
	open := tuiRow{id: "open", name: "Open in browser", action: true, meaning: "Open the room page in your default browser."}
	open.enter = func() tea.Cmd {
		return m.start(tuiCommand{verb: "Open in browser", result: "Opened in your browser.", run: func(ctx context.Context) tuiCommandResult {
			if os.Getenv("TEAMUP_WEBUI_NO_BROWSER") == "1" {
				return tuiCommandResult{stderr: "Browser opening is disabled.", err: fmt.Errorf("browser opening is disabled")}
			}
			err := webserver.OpenBrowser(ctx, web.Address)
			if err != nil {
				return tuiCommandResult{stderr: "Open " + web.Address + " in your browser.", err: err}
			}
			return tuiCommandResult{}
		}})
	}
	if web.State != "running" {
		listen.value, address.value, pair.value = "—", "—", "—"
		const stopped = "Start the web page server first."
		listen.disabled, address.disabled, pair.disabled, open.disabled = stopped, stopped, stopped, stopped
		address.meaning = ""
	}
	if m.firstReads&tuiReadWeb != 0 {
		listen = tuiPendingRow(listen.id, listen.name)
		address = tuiPendingRow(address.id, address.name)
		pair = tuiPendingRow(pair.id, pair.name)
		open = tuiPendingRow(open.id, open.name)
	}
	rows := []tuiRow{room, webRow, listen, address, pair}
	if !m.hideBrowser {
		rows = append(rows, open)
	}
	for _, setting := range []struct{ key, name string }{
		{"display_name", "Room name"},
		{"on_demand", "Auto start and stop"},
		{"idle_timeout_ms", "Stop the room after"},
	} {
		if m.firstReads&tuiReadConfig != 0 {
			rows = append(rows, tuiPendingRow(setting.key, setting.name))
			continue
		}
		for _, entry := range m.data.config.Entries {
			if entry.Key == setting.key {
				rows = append(rows, m.settingRow(entry))
			}
		}
	}
	agents := tuiRow{id: "agents", name: "Agents", value: m.agentSummary(), action: true, meaning: "See the agents in this room.", enter: func() tea.Cmd { m.tab = agentsTab; return nil }}
	if !running {
		agents.value = "—"
	}
	if m.firstReads&tuiReadAgents != 0 {
		agents = tuiPendingRow(agents.id, agents.name)
	}
	return append(rows, agents)
}

func (m *tuiModel) webServerRow(web tuiWebStatus, meaning string) tuiRow {
	if m.firstReads&tuiReadWeb != 0 {
		return tuiPendingRow("web", "Web page server")
	}
	if web.State == "" {
		web.State = "stopped"
	}
	webState, webColour := tuiState(web.State)
	webRow := tuiRow{id: "web", name: "Web page server", value: webState, colour: webColour, meaning: meaning}
	switch web.State {
	case "running":
		webRow.suffix = "  [Stop]"
		webRow.enter = func() tea.Cmd { return m.invoke("Stop the web page server", "Web page server stopped.", "web", "stop") }
	case "stopped":
		webRow.suffix = "  [Start]"
		webRow.enter = func() tea.Cmd {
			return m.invoke("Start the web page server", "Web page server started.", "web", "start")
		}
	}
	return webRow
}

func tuiPairing(pair *webserver.Pairing, now time.Time) string {
	if pair == nil {
		return "—"
	}
	switch pair.State {
	case "code":
		return fmt.Sprintf("%s  (new code in %d min)", pair.Code, max(0, int(math.Ceil(pair.Until.Sub(now).Minutes()))))
	case "locked", "unavailable":
		return pair.State + " until " + pair.Until.Local().Format("15:04")
	default:
		return "—"
	}
}
func agentCountLine(online, needs int) string {
	summary := fmt.Sprintf("Agents   %d online", online)
	switch {
	case needs == 1:
		summary += " · 1 needs you"
	case needs > 1:
		summary += fmt.Sprintf(" · %d need you", needs)
	}
	return summary
}

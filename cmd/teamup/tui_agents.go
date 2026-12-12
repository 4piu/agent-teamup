package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/project"
	tea "github.com/charmbracelet/bubbletea"
)

type tuiAgent struct {
	ID, Kind, Membership, Presence string
	Name                           string `json:"display_name"`
	ControlMode                    string `json:"control_mode"`
	MailPaused                     bool   `json:"mail_paused"`
	Activity                       *struct{ Status string }
	Worker                         *chat.Worker
	creating, historyPending       bool
}

type tuiHost struct {
	ID     string `json:"host_id"`
	Report *chat.CapabilityReport
}

type tuiApp struct {
	id, name, adapter, program string
}

var tuiApps = [...]tuiApp{
	{"claude", "Claude Code", "claude-stream-json", "claude"},
	{"codex", "Codex", "codex-app-server", "codex"},
	{"opencode", "OpenCode", "opencode-service", "opencode"},
	{"copilot", "Copilot", "copilot-acp", "copilot"},
	{"antigravity", "Antigravity", "antigravity-acp", "agy"},
}

func readTUIAgentList(executable, dir string, snapshot *tuiSnapshot) {
	if snapshot.roomErr != nil || snapshot.room.State != "running" {
		return
	}
	var response struct{ Members []tuiAgent }
	snapshot.agentsErr = tuiRead(executable, dir, &response, "agent", "list", "--json")
	if snapshot.agentsErr != nil {
		if tuiRoomStopped(dir) {
			snapshot.agentsErr = nil
			snapshot.room.State = "not_running"
		}
		return
	}
	for _, agent := range response.Members {
		if agent.Kind == "agent" && agent.Membership != "dismissed" {
			snapshot.agents = append(snapshot.agents, agent)
		}
	}
	sort.SliceStable(snapshot.agents, func(i, j int) bool {
		return strings.ToLower(snapshot.agents[i].Name) < strings.ToLower(snapshot.agents[j].Name)
	})
}

func readTUIAgentHosts(executable, dir string, snapshot *tuiSnapshot) {
	if snapshot.roomErr != nil || snapshot.room.State != "running" {
		return
	}
	var response struct{ Hosts []tuiHost }
	snapshot.hostsErr = tuiRead(executable, dir, &response, "agent", "hosts", "--json")
	if snapshot.hostsErr != nil && tuiRoomStopped(dir) {
		snapshot.hostsErr = nil
		snapshot.room.State = "not_running"
	}
	snapshot.hosts = response.Hosts
}

func readTUIAgentHistory(executable, dir, id string) (bool, error) {
	var history struct {
		Items []struct{ State, Kind string }
	}
	if err := tuiRead(executable, dir, &history, "agent", "history", id, "--limit", "1", "--json"); err != nil {
		return false, err
	}
	if len(history.Items) == 0 {
		return false, nil
	}
	first := history.Items[0]
	return first.State == "pending" && (first.Kind == "create" || first.Kind == "add_existing"), nil
}

func readTUIAgents(executable, dir string, snapshot *tuiSnapshot) {
	readTUIAgentList(executable, dir, snapshot)
	if snapshot.agentsErr != nil {
		return
	}
	readTUIAgentHosts(executable, dir, snapshot)
	if snapshot.hostsErr != nil {
		snapshot.agentsErr = snapshot.hostsErr
		return
	}
	if snapshot.room.State != "running" {
		return
	}
	for i := range snapshot.agents {
		agent := &snapshot.agents[i]
		if agent.ControlMode == "managed" && agent.Worker == nil {
			agent.creating, snapshot.agentsErr = readTUIAgentHistory(executable, dir, agent.ID)
			if snapshot.agentsErr != nil {
				return
			}
		}
	}
}

func (m *tuiModel) agentBadge(agent tuiAgent) (string, string) {
	var badge string
	switch {
	case agent.Worker != nil:
		if m.firstReads&tuiReadHosts != 0 {
			return "…", ""
		}
		switch agent.Worker.State {
		case "starting":
			badge = "Starting"
		case "running":
			badge = "Idle"
			if tuiText(agent.Worker.SubState) == "busy" {
				badge = "Working"
			}
		case "recovering":
			badge = "Recovering"
		case "limited":
			badge = "limited"
		case "stopped":
			badge = "Stopped"
		case "needs_you":
			badge = "Needs you"
		default:
			badge = "Not reported yet"
		}
		if m.agentHost(agent.Worker.HostID) == nil {
			badge = "Agent manager offline"
		}
	case agent.historyPending:
		return "…", ""
	case agent.creating:
		badge = "Creating…"
	case agent.ControlMode == "managed":
		badge = "Not reported yet"
	case agent.Presence == "online":
		badge = "Online"
		if agent.Activity != nil {
			switch agent.Activity.Status {
			case "busy":
				badge = "Working"
			case "idle":
				badge = "Idle"
			}
		}
	default:
		badge = "Offline"
	}
	switch badge {
	case "Online", "Working", "Idle":
		return badge, "32"
	case "Starting", "Stopped":
		return badge, "33"
	case "Needs you":
		return badge, "31"
	default:
		return badge, ""
	}
}

func tuiText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (m *tuiModel) agentHost(id string) *tuiHost {
	for index, host := range m.data.hosts {
		if host.ID == id {
			return &m.data.hosts[index]
		}
	}
	return nil
}

func (m *tuiModel) agentSummary() string {
	if m.data.agentsErr != nil {
		return "—"
	}
	var online, needs int
	for _, agent := range m.data.agents {
		if agent.Presence == "online" {
			online++
		}
		if agent.Worker != nil && agent.Worker.State == "needs_you" {
			needs++
		}
	}
	word := "need"
	if needs == 1 {
		word = "needs"
	}
	return fmt.Sprintf("%d online · %d %s you", online, needs, word)
}

func (m *tuiModel) currentAgent() *tuiAgent {
	for index, agent := range m.data.agents {
		if agent.ID == m.agentID {
			return &m.data.agents[index]
		}
	}
	return nil
}

func (m *tuiModel) pageTitle() string {
	if m.tab == pluginsTab {
		if plugin := m.currentPlugin(); plugin != nil {
			return tuiPluginName(*plugin)
		}
	}
	if m.tab != agentsTab || m.roomState() != "running" {
		return ""
	}
	if _, err := m.agentReadError(); err != nil {
		return ""
	}
	if m.creation != nil {
		return "Add an agent"
	}
	if m.connecting {
		return "Connect a coding app"
	}
	if agent := m.currentAgent(); agent != nil {
		return agent.Name
	}
	return ""
}

func (m *tuiModel) agentReadError() (string, error) {
	switch {
	case m.data.agentsErr != nil:
		return "agents", m.data.agentsErr
	case m.data.hostsErr != nil:
		return "agent hosts", m.data.hostsErr
	default:
		return "agent history", m.data.agentHistoryErr
	}
}

func (m *tuiModel) agentRows() []tuiRow {
	state := m.roomState()
	if state != "running" && state != "pending" {
		return []tuiRow{{id: "start-room", name: "[Start the room]", value: "Agents show while the room is running.", enter: func() tea.Cmd {
			return m.invoke("Start the room", "Room started.", "start")
		}}}
	}
	if m.firstReads&tuiReadAgents != 0 {
		return []tuiRow{tuiPendingRow("agents-pending", "")}
	}
	if m.connecting {
		return m.connectorRows()
	}
	if m.creation != nil {
		return m.creationRows()
	}
	if agent := m.currentAgent(); agent != nil {
		return m.agentDetail(*agent)
	}

	rows := make([]tuiRow, 0, len(m.data.agents)+2)
	for _, agent := range m.data.agents {
		badge, colour := m.agentBadge(agent)
		suffix := ""
		if agent.MailPaused {
			suffix = " · messages paused"
		}
		if agent.Worker != nil && tuiText(agent.Worker.Model) != "" {
			suffix += "  " + *agent.Worker.Model
		}
		row := tuiRow{id: agent.ID, name: agent.Name, value: badge, suffix: suffix, colour: colour, meaning: "See this agent's controls.", enter: func() tea.Cmd {
			m.agentID, m.agentRow = agent.ID, ""
			m.offset[agentsTab] = 0
			return nil
		}}
		if agent.historyPending || (agent.Worker != nil && m.firstReads&tuiReadHosts != 0) {
			row.enter = nil
		}
		rows = append(rows, row)
	}
	add := tuiRow{id: "add", name: "+ Add an agent", action: true, meaning: "Create an agent managed by this room.", enter: func() tea.Cmd {
		m.creation = &tuiCreation{}
		m.agentRow = "app"
		return m.chooseApp()
	}}
	switch {
	case m.firstReads&(tuiReadHosts|tuiReadConfig) != 0:
		add.value, add.enter = "…", nil
	case len(m.data.hosts) == 0:
		add.disabled = "Turn on the Agent manager in Plugins first."
	}
	connect := tuiRow{id: "connect", name: "+ Connect a coding app", action: true, meaning: "Connect a coding app on this computer.", enter: func() tea.Cmd {
		m.connecting, m.agentRow = true, ""
		return nil
	}}
	return append(rows, add, connect)
}

func (m *tuiModel) agentDetail(agent tuiAgent) []tuiRow {
	badge, colour := m.agentBadge(agent)
	rows := []tuiRow{{id: "state", name: "State", value: badge, colour: colour, meaning: "The agent's current state."}}
	var managed []tuiRow
	if agent.ControlMode == "managed" {
		managed = m.managedAgentRows(agent)
		for _, row := range managed {
			if row.id == "run" {
				break
			}
			rows = append(rows, row)
		}
	}
	messages, verb, result := "On", "pause", "paused"
	if agent.MailPaused {
		messages, verb, result = "Paused", "resume", "resumed"
	}
	rows = append(rows, tuiRow{id: "messages", name: "Messages", value: messages, meaning: "Pause or resume delivery to this agent.", enter: func() tea.Cmd {
		return m.invoke(verb+" messages", "Messages to "+agent.Name+" "+result+".", "agent", verb, agent.ID)
	}})
	for _, row := range managed {
		if row.id != "model" && row.id != "effort" {
			rows = append(rows, row)
		}
	}

	remove := tuiRow{id: "remove", name: "Remove from room", action: true, meaning: "Choose what to do with the agent's conversation."}
	remove.enter = func() tea.Cmd {
		return m.pick(remove.name, "keep", []tuiChoice{
			{label: "Keep its conversation", value: "keep"},
			{label: "Archive its conversation", value: "archive"},
			{label: "Delete its conversation", value: "delete"},
		}, func(choice string) tea.Cmd {
			return m.confirm("Remove "+agent.Name+" from the room?", func() tea.Cmd {
				return m.start(tuiCommand{verb: "Remove " + agent.Name, result: "Removed " + agent.Name + ".", args: []string{"agent", "remove", agent.ID, "--conversation", choice, "--yes"}, finish: func() {
					m.agentID, m.agentRow = "", ""
				}})
			})
		})
	}
	return append(rows, remove)
}

func (m *tuiModel) managedAgentRows(agent tuiAgent) []tuiRow {
	worker := agent.Worker
	host := (*tuiHost)(nil)
	model, effort := "", ""
	if worker != nil {
		host = m.agentHost(worker.HostID)
		model, effort = tuiText(worker.Model), tuiText(worker.Effort)
	}
	var models []chat.WorkerModelChoice
	if host != nil && host.Report != nil {
		for _, adapter := range host.Report.Adapters {
			if adapter.Adapter == worker.Adapter {
				models = adapter.Models
				break
			}
		}
	}
	change := func(selected string, args ...string) tea.Cmd {
		return m.invoke("Change "+agent.Name+"'s model", "Changing "+agent.Name+"'s model to "+selected+"…", append([]string{"agent", "model", agent.ID, "--model", selected}, args...)...)
	}
	value := model
	if value == "" {
		value = "—"
	}
	modelRow := tuiRow{id: "model", name: "Model", value: value, meaning: "Choose the model the agent uses.", enter: func() tea.Cmd {
		return m.pick("Model", model, tuiModels(models, ""), func(choice string) tea.Cmd { return change(choice) })
	}}
	rows := []tuiRow{modelRow}
	for _, choice := range models {
		if choice.Model == model && len(choice.Efforts) > 0 {
			options := make([]tuiChoice, 0, len(choice.Efforts))
			for _, level := range choice.Efforts {
				options = append(options, tuiChoice{label: level, value: level})
			}
			rows = append(rows, tuiRow{id: "effort", name: "Reasoning effort", value: effort, meaning: "Choose how much reasoning the model uses.", enter: func() tea.Cmd {
				return m.pick("Reasoning effort", effort, options, func(level string) tea.Cmd { return change(model, "--effort", level) })
			}})
			break
		}
	}
	verb, progress, button := "stop", "Stopping", "[Stop]"
	if worker == nil || worker.State == "stopped" {
		verb, progress, button = "start", "Starting", "[Start]"
	}
	rows = append(rows,
		tuiRow{id: "run", name: "Run", value: button, meaning: "Start or stop this agent.", enter: func() tea.Cmd {
			return m.invoke(verb+" "+agent.Name, progress+" "+agent.Name+"…", "agent", verb, agent.ID)
		}},
		tuiRow{id: "stop-task", name: "Stop current task", action: true, meaning: "Ask the agent to stop its current task.", enter: func() tea.Cmd {
			return m.invoke("Stop the current task", "Asked "+agent.Name+" to stop its current task.", "agent", "stop-task", agent.ID)
		}},
		tuiRow{id: "clear", name: "Clear conversation", action: true, meaning: "Start again with an empty conversation.", enter: func() tea.Cmd {
			return m.confirm("Clear "+agent.Name+"'s conversation? It starts again with an empty conversation.", func() tea.Cmd {
				return m.invoke("Clear "+agent.Name+"'s conversation", "Clearing "+agent.Name+"'s conversation…", "agent", "clear", agent.ID)
			})
		}},
		tuiRow{id: "compact", name: "Compact conversation", action: true, meaning: "Ask the app to compact the conversation.", enter: func() tea.Cmd {
			return m.invoke("Compact "+agent.Name+"'s conversation", "Compacting "+agent.Name+"'s conversation…", "agent", "compact", agent.ID)
		}},
	)
	if host == nil {
		for i := range rows {
			rows[i].disabled = "Its agent manager is offline."
		}
	}
	return rows
}

type tuiCreationStep int

const (
	tuiCreateApp tuiCreationStep = iota
	tuiCreateModel
	tuiCreateEffort
	tuiCreateName
)

type tuiCreation struct {
	template, model, effort, name, app, adapter string
	efforts                                     []tuiChoice
	step                                        tuiCreationStep
}

func (m *tuiModel) creationRows() []tuiRow {
	c := m.creation
	rows := []tuiRow{{id: "app", name: "App", value: c.app, enter: m.chooseApp}}
	if c.step >= tuiCreateModel {
		rows = append(rows, tuiRow{id: "model", name: "Model", value: c.model, enter: m.chooseCreationModel})
	}
	if c.step >= tuiCreateEffort && len(c.efforts) > 0 {
		rows = append(rows, tuiRow{id: "effort", name: "Reasoning effort", value: c.effort, enter: m.chooseCreationEffort})
	}
	if c.step >= tuiCreateName {
		rows = append(rows,
			tuiRow{id: "name", name: "Name", value: c.name, enter: m.editAgentName},
			tuiRow{id: "create", name: "[Create]", meaning: "Create the agent with these settings.", enter: func() tea.Cmd {
				args := []string{"agent", "create", "--template", c.template, "--folder", m.cwd, "--model", c.model}
				if c.effort != "" {
					args = append(args, "--effort", c.effort)
				}
				args = append(args, "--name", c.name)
				return m.start(tuiCommand{verb: "Create " + c.name, result: "Creating " + c.name + "…", args: args, finish: func() {
					m.creation, m.agentRow = nil, ""
				}})
			}},
		)
		if c.name == "" {
			rows[len(rows)-1].disabled = "Enter a name first."
		}
	}
	return rows
}

func (m *tuiModel) chooseApp() tea.Cmd {
	var templates map[string]struct{ Adapter string }
	_ = json.Unmarshal(m.data.config.Templates, &templates)
	appNames := make(map[string]string, len(tuiApps))
	for _, app := range tuiApps {
		appNames[app.id] = app.name
	}
	available := map[string]bool{}
	for _, host := range m.data.hosts {
		if host.Report != nil {
			for _, adapter := range host.Report.Adapters {
				available[adapter.Adapter] = available[adapter.Adapter] || adapter.Available
			}
		}
	}
	var options []tuiChoice
	counts := map[string]int{}
	for _, id := range configprovider.TemplateIDs(m.data.config.Templates) {
		adapter := templates[id].Adapter
		if !available[adapter] {
			continue
		}
		app := tuiAppForAdapter(adapter)
		label := appNames[app]
		if label == "" {
			label = adapter
		}
		counts[label]++
		options = append(options, tuiChoice{label: label, value: id})
	}
	for i := range options {
		if counts[options[i].label] > 1 {
			options[i].hint = options[i].value
		}
	}

	c := m.creation
	cmd := m.pick("App", c.template, options, func(id string) tea.Cmd {
		c.template, c.adapter, c.model, c.effort, c.name, c.step = id, templates[id].Adapter, "", "", "", tuiCreateModel
		c.efforts = nil
		for _, option := range options {
			if option.value == id {
				c.app = option.label
				break
			}
		}
		m.agentRow = "model"
		return m.chooseCreationModel()
	})
	m.dialog.back = m.backCreation
	if len(options) == 0 {
		m.dialog.emptyText = []string{"No app for agents is installed here. Install Codex, Claude Code, OpenCode, Copilot or Antigravity, then try again."}
		var reasons []string
		for _, host := range m.data.hosts {
			if host.Report == nil {
				continue
			}
			for _, adapter := range host.Report.Adapters {
				reason := adapter.UnavailableReason
				if !available[adapter.Adapter] && reason != "" && !slices.Contains(reasons, reason) {
					reasons = append(reasons, reason)
				}
			}
		}
		if len(reasons) != 0 {
			m.dialog.emptyText = append(m.dialog.emptyText, strings.Join(reasons, " "))
		}
	}
	return cmd
}

func tuiAppForAdapter(id string) string {
	for _, app := range tuiApps {
		if id == app.adapter || id == app.id || strings.HasPrefix(id, app.id+"-") {
			return app.id
		}
	}
	return ""
}

func tuiModels(models []chat.WorkerModelChoice, first string) []tuiChoice {
	var options []tuiChoice
	if first != "" {
		options = append(options, tuiChoice{label: first, value: first})
	}
	for _, model := range models {
		if model.Model != first {
			options = append(options, tuiChoice{label: model.Model, value: model.Model})
		}
	}
	return options
}

func (m *tuiModel) chooseCreationModel() tea.Cmd {
	c := m.creation
	for _, host := range m.data.hosts {
		if host.Report == nil {
			continue
		}
		for _, adapter := range host.Report.Adapters {
			if adapter.Adapter != c.adapter || !adapter.Available {
				continue
			}
			options := tuiModels(adapter.Models, tuiText(adapter.DefaultModel))
			if len(options) == 0 {
				continue
			}
			cmd := m.pick("Model", c.model, options, func(choice string) tea.Cmd {
				c.model, c.effort, c.efforts = choice, "", nil
				for _, model := range adapter.Models {
					if model.Model == choice {
						c.efforts = tuiEfforts(model.Efforts, tuiText(adapter.DefaultEffort))
						break
					}
				}
				if len(c.efforts) > 0 {
					c.step, m.agentRow = tuiCreateEffort, "effort"
					return m.chooseCreationEffort()
				}
				return m.enterCreationName()
			})
			m.dialog.back = m.backCreation
			return cmd
		}
	}
	m.result = "No models are available for this app."
	return nil
}

func tuiEfforts(levels []string, preferred string) []tuiChoice {
	options := make([]tuiChoice, 0, len(levels))
	hasDefault := slices.Contains(levels, preferred)
	if hasDefault {
		options = append(options, tuiChoice{label: preferred, value: preferred})
	}
	for _, level := range levels {
		if !hasDefault || level != preferred {
			options = append(options, tuiChoice{label: level, value: level})
		}
	}
	return options
}

func (m *tuiModel) chooseCreationEffort() tea.Cmd {
	c := m.creation
	cmd := m.pick("Reasoning effort", c.effort, c.efforts, func(level string) tea.Cmd {
		c.effort = level
		return m.enterCreationName()
	})
	m.dialog.back = m.backCreation
	return cmd
}

func (m *tuiModel) enterCreationName() tea.Cmd {
	c := m.creation
	c.step, m.agentRow = tuiCreateName, "name"
	if c.name == "" {
		names := make(map[string]bool, len(m.data.agents))
		for _, agent := range m.data.agents {
			names[agent.Name] = true
		}
		for number := 1; ; number++ {
			name := fmt.Sprintf("%s agent %d", c.app, number)
			if !names[name] {
				c.name = name
				break
			}
		}
	}
	return m.editAgentName()
}

func (m *tuiModel) editAgentName() tea.Cmd {
	cmd := m.edit("Name", m.creation.name, func(name string) tea.Cmd {
		m.creation.name = strings.TrimSpace(name)
		m.agentRow = "create"
		return nil
	})
	m.dialog.back = m.backCreation
	return cmd
}

func (m *tuiModel) backCreation() {
	switch m.creation.step {
	case tuiCreateName:
		if len(m.creation.efforts) != 0 {
			m.creation.step, m.agentRow = tuiCreateEffort, "effort"
			return
		}
		m.creation.step, m.agentRow = tuiCreateModel, "model"
	case tuiCreateEffort:
		m.creation.step, m.agentRow = tuiCreateModel, "model"
	case tuiCreateModel:
		m.creation.step, m.agentRow = tuiCreateApp, "app"
	default:
		m.creation, m.agentRow = nil, ""
	}
}

func (m *tuiModel) connectorRows() []tuiRow {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	selected, _ := project.Discover(ctx, m.cwd)
	rows := make([]tuiRow, 0, len(tuiApps))
	for _, app := range tuiApps {
		row := tuiRow{id: app.id, name: app.name, value: "found", meaning: "Connect " + app.name + " to this room."}
		if selected.Root != "" && cli.ConnectorInstalled(selected, app.id, m.executable) {
			row.value = "connected"
		} else if _, err := exec.LookPath(app.program); err != nil {
			row.value, row.disabled = "not found on this computer", "This app was not found on this computer."
		} else {
			row.enter = func() tea.Cmd {
				return m.invoke("Connect "+app.name, "Connected "+app.name+".", "connector", app.id, "install")
			}
		}
		rows = append(rows, row)
	}
	return rows
}

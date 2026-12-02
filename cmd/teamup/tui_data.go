package main

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
	tea "github.com/charmbracelet/bubbletea"
)

func (m *tuiModel) workerActions() []tuiAction {
	output, err := queryJSON(m.executable, m.cwd, "worker", "list", "--json")
	if err != nil {
		return []tuiAction{{Label: "Couldn't read the agents", DisabledReason: err.Error()}}
	}
	var page struct {
		Members []struct {
			ID          string `json:"id"`
			Kind        string `json:"kind"`
			DisplayName string `json:"display_name"`
			Membership  string `json:"membership"`
			ControlMode string `json:"control_mode"`
			MailPaused  bool   `json:"mail_paused"`
			Presence    string `json:"presence"`
			Activity    *struct {
				Status string `json:"status"`
			} `json:"activity"`
			Worker *struct {
				Limits   []any   `json:"limits"`
				State    string  `json:"state"`
				SubState *string `json:"sub_state"`
				HostID   string  `json:"host_id"`
				Adapter  string  `json:"adapter"`
				Model    string  `json:"model"`
			} `json:"worker"`
		} `json:"members"`
	}
	if json.Unmarshal(output, &page) != nil {
		return []tuiAction{{Label: "Couldn't read the agents", DisabledReason: "invalid worker list"}}
	}
	output, err = queryJSON(m.executable, m.cwd, "worker", "hosts", "--json")
	if err != nil {
		return []tuiAction{{Label: "Couldn't read the agents", DisabledReason: err.Error()}}
	}
	var hosts struct {
		Hosts []struct {
			HostID string `json:"host_id"`
			Report *struct {
				Adapters []struct {
					Adapter       string   `json:"adapter"`
					RemoveOptions []string `json:"remove_options"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	if json.Unmarshal(output, &hosts) != nil {
		return []tuiAction{{Label: "Couldn't read the agents", DisabledReason: "invalid host list"}}
	}
	out := []tuiAction{}
	for _, member := range page.Members {
		if member.Kind != "agent" || member.Membership == "dismissed" {
			continue
		}
		badge := "Offline"
		if member.Presence == "online" {
			badge = "Online"
			if member.Activity != nil {
				switch member.Activity.Status {
				case "busy":
					badge = "Working"
				case "idle":
					badge = "Idle"
				}
			}
		}
		offline := false
		model := ""
		options := []string{"keep"}
		if w := member.Worker; w != nil {
			model = w.Model
			badge = map[string]string{"starting": "Starting", "running": "Idle", "recovering": "Recovering", "limited": "limited", "stopped": "Stopped", "needs_you": "Needs you"}[w.State]
			if w.State == "running" && w.SubState != nil && *w.SubState == "busy" {
				badge = "Working"
			}
			offline = true
			for _, host := range hosts.Hosts {
				if host.HostID == w.HostID {
					offline = false
					if host.Report == nil {
						continue
					}
					for _, adapter := range host.Report.Adapters {
						if adapter.Adapter == w.Adapter {
							options = adapter.RemoveOptions
						}
					}
				}
			}
			if offline {
				badge = "Host offline"
			}
		} else if member.ControlMode == "managed" {
			badge = "Not reported yet"
			output, err = queryJSON(m.executable, m.cwd, "worker", "history", member.ID, "--limit", "1", "--json")
			if err != nil {
				return []tuiAction{{Label: "Couldn't read the agents", DisabledReason: err.Error()}}
			}
			var history struct {
				Items []struct {
					Kind  string `json:"kind"`
					State string `json:"state"`
				} `json:"items"`
			}
			if json.Unmarshal(output, &history) != nil {
				return []tuiAction{{Label: "Couldn't read the agents", DisabledReason: "invalid worker history"}}
			}
			if len(history.Items) > 0 && history.Items[0].State == "pending" && (history.Items[0].Kind == "create" || history.Items[0].Kind == "add_existing") {
				badge = "Creating…"
			}
		}
		state := badge
		if member.Worker != nil {
			if cell := cli.RuntimeLimitsCell(member.Worker.Limits, time.Now()); cell != "" {
				badge += " · " + cell
			}
		}
		if member.MailPaused {
			badge += " · mail paused"
		}
		out = append(out, tuiAction{ID: "worker-member:" + member.ID, Label: member.DisplayName, Detail: badge, Managed: member.ControlMode == "managed", HostOffline: offline, MailPaused: member.MailPaused, RemoveOptions: options, State: state, Model: model, Online: member.Presence == "online"})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Label) < strings.ToLower(out[j].Label)
	})
	return out
}

func workerPanelActions(member string, selected tuiAction) []tuiAction {
	pause := "pause"
	label := "Pause messages"
	if selected.MailPaused {
		pause = "resume"
		label = "Resume messages"
	}
	actions := []tuiAction{{ID: pause, Label: label, Argv: []string{"worker", pause, member}}}
	if selected.Managed && !selected.HostOffline {
		for _, a := range []struct{ kind, label string }{{"start", "Start"}, {"stop", "Stop"}, {"clear", "Clear"}, {"compact", "Compact"}, {"stop-task", "Stop current task"}} {
			actions = append(actions, tuiAction{ID: a.kind, Label: a.label, Argv: []string{"worker", a.kind, member}})
		}
		actions = append(actions, tuiAction{ID: "model", Label: "Change model", Detail: "Enter a model and optional reasoning effort"})
	}
	actions = append(actions, tuiAction{ID: "remove", Label: "Remove", RemoveOptions: selected.RemoveOptions})
	return actions
}

func (m *tuiModel) pluginActions() []tuiAction {
	fail := func(err string) []tuiAction {
		return []tuiAction{{Label: "Couldn't read the plugins", DisabledReason: err}}
	}
	output, err := queryJSON(m.executable, m.cwd, "plugin", "list", "--json")
	if err != nil {
		return fail(err.Error())
	}
	var registered struct {
		Plugins []struct {
			PluginID string `json:"plugin_id"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(output, &registered); err != nil {
		return fail(err.Error())
	}
	if len(registered.Plugins) == 0 {
		return nil
	}

	output, err = queryJSON(m.executable, m.cwd, "plugin", "status", "--json")
	if err != nil {
		return fail(err.Error())
	}
	var status struct {
		Plugins []struct {
			PluginID string `json:"plugin_id"`
			Enabled  bool   `json:"enabled"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(output, &status); err != nil {
		return fail(err.Error())
	}
	enabled := make(map[string]bool, len(status.Plugins))
	for _, plugin := range status.Plugins {
		enabled[plugin.PluginID] = plugin.Enabled
	}
	// A registered plugin may never have been enabled, in which case the
	// server has no enablement row for it.
	rows := make([]tuiAction, 0, len(registered.Plugins))
	for _, plugin := range registered.Plugins {
		rows = append(rows, tuiAction{ID: "plugin-id:" + plugin.PluginID, Label: plugin.PluginID, Enabled: enabled[plugin.PluginID]})
	}
	return rows
}

type tuiSnapshot struct {
	status          tuiStatus
	agents, plugins []tuiAction
}

func (m *tuiModel) requestRefresh() tea.Cmd {
	if m.refreshing {
		m.refreshAgain = true
		return nil
	}
	m.refreshing = true
	executable, cwd := m.executable, m.cwd
	return func() tea.Msg {
		reader := tuiModel{executable: executable, cwd: cwd}
		return reader.readSnapshot()
	}
}

func (m *tuiModel) readSnapshot() tuiSnapshot {
	snapshot := tuiSnapshot{status: inspectTUIStatus(m.cwd)}
	if snapshot.status.setUp() && snapshot.status.RootRefusal == nil {
		// The worker CLI obtains a live client and may wake a stopped room.
		if snapshot.status.Server == "running" {
			snapshot.agents = m.workerActions()
		}
		snapshot.plugins = m.pluginActions()
	}
	return snapshot
}

func (m *tuiModel) applySnapshot(snapshot tuiSnapshot) tea.Cmd {
	m.refreshing = false
	if m.refreshAgain {
		m.refreshAgain = false
		return m.requestRefresh()
	}
	if m.runner != nil && (m.action.ID == "server-up" || m.action.ID == "server-down") {
		snapshot.status.Server = m.status.Server
	}
	m.status = snapshot.status
	if m.status.RootRefusal != nil && m.runner == nil {
		return tea.Quit
	}

	m.agentsError = tuiReadFailure(snapshot.agents)
	if m.agentsError == "" {
		index := m.index[agentsTab]
		if index < len(m.agents) {
			id := m.agents[index].ID
			for i, agent := range snapshot.agents {
				if agent.ID == id {
					m.index[agentsTab] = i
					break
				}
			}
		}
		m.agents = snapshot.agents
		m.index[agentsTab] = min(m.index[agentsTab], len(m.agents))
	}
	m.pluginsError = tuiReadFailure(snapshot.plugins)
	if m.pluginsError == "" {
		m.plugins = snapshot.plugins
		m.index[pluginsTab] = min(m.index[pluginsTab], max(0, len(m.plugins)-1))
	}
	return nil
}

// A failed read replaces only the affected list. Its last successful data
// still identifies the selected row when the next refresh succeeds.
func tuiReadFailure(rows []tuiAction) string {
	if len(rows) == 1 && rows[0].ID == "" && rows[0].DisabledReason != "" {
		return rows[0].Label + ": " + rows[0].DisabledReason
	}
	return ""
}

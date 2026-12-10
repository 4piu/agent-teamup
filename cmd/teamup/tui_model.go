package main

import (
	"os"
	"os/exec"
	"strconv"

	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/colorprofile"
)

type tuiTab int

const (
	homeTab tuiTab = iota
	agentsTab
	pluginsTab
	helpTab
)

var tabNames = [...]string{"Home", "Agents", "Plugins", "Help"}

const addAgentRow = "+ Add an agent"

type tuiScreen int

const (
	screenHome tuiScreen = iota
	screenSelect
	screenForm
	screenTypedConfirm
	screenConfirm
	screenOutput
	screenResult
)

type harnessChoice struct {
	id        string
	available bool
}

type tuiPanel struct {
	purpose, title string
	actions        []tuiAction
	index, offset  int
}

type tuiCancel int

const (
	cancelNone tuiCancel = iota
	cancelResult
	cancelClose
	cancelQuit
)

type tuiModel struct {
	executable, cwd              string
	status                       tuiStatus
	tab                          tuiTab
	screen, returnScreen         tuiScreen
	index, offset                [len(tabNames)]int
	panels                       []tuiPanel
	agents, plugins              []tuiAction
	agentsError, pluginsError    string
	harnesses                    []harnessChoice
	action                       tuiAction
	input                        textinput.Model
	formKind, formBinding        string
	runner                       *childRun
	result                       string
	output                       strings.Builder
	outputOffset                 int
	followOutput                 bool
	width, height                int
	showHelp, noColor, destroyed bool
	cancelRequested              tuiCancel
	refreshing, refreshAgain     bool
}

func newTUIModel(executable string) *tuiModel {
	cwd, _ := os.Getwd()
	status := inspectTUIStatus(cwd)
	_, noColor := os.LookupEnv("NO_COLOR")
	m := &tuiModel{
		executable: executable, cwd: cwd, status: status,
		width: 100, height: 30,
		noColor: noColor || colorprofile.Detect(os.Stdout, os.Environ()) == colorprofile.NoTTY,
		input:   textinput.New(),
	}
	for _, id := range []string{"claude", "codex", "opencode", "copilot"} {
		_, err := exec.LookPath(id)
		m.harnesses = append(m.harnesses, harnessChoice{id: id, available: err == nil})
	}
	m.input.Prompt = "> "
	m.input.Width = m.width - 6
	m.showTab()
	return m
}

type tuiRefreshTick struct{}

func tuiTick() tea.Cmd {
	return tea.Tick(5*time.Second, func(time.Time) tea.Msg { return tuiRefreshTick{} })
}

func (m *tuiModel) Init() tea.Cmd {
	return tea.Batch(m.requestRefresh(), tuiTick())
}

func (m *tuiModel) showTab() {
	m.screen = screenHome
}

func (m *tuiModel) switchTab(tab tuiTab) tea.Cmd {
	m.tab = tab
	m.panels = nil
	m.showTab()
	if !m.refreshing && (tab == homeTab || tab == agentsTab) {
		return m.requestRefresh()
	}
	return nil
}

func (m *tuiModel) openSelect(purpose, title string, actions []tuiAction) {
	m.panels = append(m.panels, tuiPanel{purpose: purpose, title: title, actions: actions})
	m.screen = screenSelect
}

func (m *tuiModel) closePanel() {
	m.panels = m.panels[:len(m.panels)-1]
	if len(m.panels) == 0 {
		m.showTab()
	}
}

func (m *tuiModel) addAgent() {
	web := homeActions(m.status)[0]
	web.Label = "Create an agent in the room page"
	m.openSelect("add", "Add an agent", []tuiAction{{ID: "connect", Label: "Connect a coding tool"}, web})
}

func (m *tuiModel) openConnect() {
	actions := make([]tuiAction, 0, len(m.harnesses))
	for _, h := range m.harnesses {
		a := tuiAction{ID: "connector", Label: h.id, Argv: []string{"connector", h.id, "install"}}
		if !h.available {
			a.DisabledReason = "not found on this machine"
		}
		actions = append(actions, a)
	}
	m.openSelect("connect", "Connect a coding tool", actions)
}

func (m *tuiModel) chooseSelected(a tuiAction) tea.Cmd {
	if a.DisabledReason != "" {
		return nil
	}
	switch a.ID {
	case "add":
		m.addAgent()
	case "connect":
		m.openConnect()
	case "model":
		m.startForm("worker-model", "model [reasoning-effort]")
	case "remove":
		options := make([]tuiAction, 0, len(a.RemoveOptions))
		for _, option := range a.RemoveOptions {
			label := map[string]string{"keep": "Keep conversation", "archive": "Archive conversation", "delete": "Delete conversation"}[option]
			if label != "" {
				options = append(options, tuiAction{ID: "remove-" + option, Label: label, Argv: []string{"agent", "remove", m.formBinding, "--conversation", option, "--yes"}})
			}
		}
		m.openSelect("worker-remove", "Remove agent", options)
	default:
		if member, ok := strings.CutPrefix(a.ID, "worker-member:"); ok {
			m.formBinding = member
			m.openSelect("worker-action", a.Label, workerPanelActions(member, a))
		} else {
			return m.setAction(a)
		}
	}
	return nil
}

func (m *tuiModel) normalActions() []tuiAction {
	switch m.tab {
	case homeTab:
		if !m.status.setUp() {
			return nil
		}
		return homeActions(m.status)
	case agentsTab:
		if m.agentsError != "" {
			return nil
		}
		rows := append([]tuiAction(nil), m.agents...)
		return append(rows, tuiAction{ID: "add", Label: addAgentRow})
	case pluginsTab:
		if m.pluginsError != "" {
			return nil
		}
		return m.plugins
	case helpTab:
		return []tuiAction{
			{ID: "diagnostics", Label: "Find problems", Argv: []string{"check"}, ReadOnly: true},
			{ID: "version", Label: "Version", Argv: []string{"version"}, ReadOnly: true},
			{ID: "help", Label: "All commands", Argv: []string{"help"}, ReadOnly: true},
			{ID: "destroy", Label: "Remove Teamup from this project", Argv: []string{"delete", "--yes"}, Destructive: true, ExitOnSuccess: true},
		}
	}
	return nil
}

func pluginToggle(a tuiAction) tuiAction {
	id := a.Label
	if !a.Enabled {
		return tuiAction{ID: "plugin-enable", Label: "Enable " + id, Argv: []string{"plugin", "enable", id}}
	}
	result := tuiAction{ID: "plugin-disable", Label: "Disable " + id, Argv: []string{"plugin", "disable", id}}
	if id == "teamup.session-manager" {
		result.Argv = append(result.Argv, "--yes")
		result.Destructive = true
	}
	return result
}

func (m *tuiModel) setAction(a tuiAction) tea.Cmd {
	if a.DisabledReason != "" {
		return nil
	}
	if m.screen == screenHome || m.screen == screenSelect {
		m.returnScreen = m.screen
	}
	m.action = a
	m.outputOffset = 0
	m.result = ""
	if a.ReadOnly {
		return m.beginRun()
	}
	if a.Destructive {
		m.input.SetValue("")
		m.input.Placeholder = "type yes"
		m.input.Focus()
		m.screen = screenTypedConfirm
	} else {
		m.screen = screenConfirm
	}
	return nil
}

func (m *tuiModel) startForm(kind, prompt string) {
	m.returnScreen = m.screen
	m.formKind = kind
	m.input.SetValue("")
	m.input.Placeholder = prompt
	m.input.Focus()
	m.screen = screenForm
}

func (m *tuiModel) finishForm(value string) tea.Cmd {
	m.input.Blur()
	switch m.formKind {
	case "worker-model":
		fields := strings.Fields(value)
		if len(fields) < 1 || len(fields) > 2 {
			m.result, m.screen = "Enter a model and optional reasoning effort.", screenResult
			return nil
		}
		effort := ""
		if len(fields) == 2 {
			effort = fields[1]
		}
		argv, err := configureWorkerArgv(m.formBinding, fields[0], effort)
		if err != nil {
			m.result, m.screen = err.Error(), screenResult
			return nil
		}
		return m.setAction(tuiAction{ID: "configure-worker", Label: "Change agent model", Argv: argv})
	}
	return nil
}

func (m *tuiModel) beginRun() tea.Cmd {
	m.output.Reset()
	m.outputOffset, m.followOutput = 0, true
	m.output.WriteString(quoteArgv(m.executable, m.action.Argv) + "\n\n")
	r, err := startChild(m.executable, m.action.Argv)
	if err != nil {
		return m.childUpdate(childEvent{done: true, err: err})
	}
	m.runner, m.screen = r, screenOutput
	switch m.action.ID {
	case "server-up":
		m.status.Server = "starting"
	case "server-down":
		m.status.Server = "stopping"
	}
	return awaitChild(r)
}

func (m *tuiModel) childUpdate(event childEvent) tea.Cmd {
	m.output.WriteString(event.text)
	if !event.done {
		return awaitChild(m.runner)
	}
	m.runner = nil
	cancel := m.cancelRequested
	m.cancelRequested = cancelNone
	if cancel == cancelQuit {
		return tea.Quit
	}
	ok := event.err == nil && cancel == cancelNone
	webClosed := m.action.WebUI && cancel != cancelNone
	if ok && m.action.ExitOnSuccess {
		m.destroyed, m.result = true, "Teamup project destroyed."
		return tea.Quit
	}
	refresh := m.requestRefresh()
	m.result = "Completed successfully."
	if cancel != cancelNone {
		m.result = "Command cancelled."
	} else if event.err != nil {
		m.result = "Failed: " + event.err.Error()
	}
	if webClosed || cancel == cancelClose {
		m.dismissCommand()
	} else {
		m.screen = screenResult
	}
	return refresh
}

func (m *tuiModel) dismissCommand() {
	m.input.Blur()
	m.screen = m.returnScreen
	if m.screen != screenSelect || len(m.panels) == 0 {
		m.showTab()
	}
}

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		if v.Width > 0 && v.Height > 0 {
			m.width, m.height = v.Width, v.Height
			m.input.Width = max(1, m.width-6)
		}
	case tuiRefreshTick:
		if !m.refreshing && (m.tab == homeTab || m.tab == agentsTab) {
			cmd = m.requestRefresh()
		}
		cmd = tea.Batch(cmd, tuiTick())
	case tuiSnapshot:
		cmd = m.applySnapshot(v)
	case childEvent:
		cmd = m.childUpdate(v)
	case tea.KeyMsg:
		cmd = m.key(v)
	default:
		if m.screen == screenForm || m.screen == screenTypedConfirm {
			m.input, cmd = m.input.Update(msg)
		}
	}
	m.keepSelectionVisible()
	return m, cmd
}

func (m *tuiModel) key(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	form := m.screen == screenForm || m.screen == screenTypedConfirm
	if key == "ctrl+c" {
		if m.runner == nil {
			return tea.Quit
		}
		if m.cancelRequested == cancelNone {
			m.cancelRequested = cancelResult
		}
		m.runner.cancel()
		return nil
	}
	if m.showHelp {
		m.showHelp = false
		return nil
	}
	if key == "?" && !form {
		m.showHelp = true
		return nil
	}
	if key == "q" && !form {
		if m.runner == nil {
			return tea.Quit
		}
		m.cancelRequested = cancelQuit
		m.runner.cancel()
		return nil
	}
	if form {
		switch key {
		case "esc":
			m.dismissCommand()
		case "enter":
			value := strings.TrimSpace(m.input.Value())
			if m.screen == screenForm {
				return m.finishForm(value)
			}
			m.input.Blur()
			if value == "yes" {
				m.screen = screenConfirm
			} else {
				m.result, m.screen = "Action cancelled: type yes exactly.", screenResult
			}
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return cmd
		}
		return nil
	}
	switch m.screen {
	case screenConfirm:
		switch key {
		case "esc":
			m.dismissCommand()
		case "enter", "y":
			return m.beginRun()
		}
		return m.scrollOutput(key)
	case screenOutput, screenResult:
		if key == "esc" && m.runner != nil {
			if m.cancelRequested != cancelQuit {
				m.cancelRequested = cancelClose
			}
			m.runner.cancel()
			return nil
		}
		if m.screen == screenResult && (key == "esc" || key == "enter") {
			m.dismissCommand()
			return nil
		}
		return m.scrollOutput(key)
	}
	if key >= "1" && key <= "4" && len(key) == 1 {
		tab, _ := strconv.Atoi(key)
		return m.switchTab(tuiTab(tab - 1))
	}
	if m.screen == screenSelect {
		panel := &m.panels[len(m.panels)-1]
		switch key {
		case "esc":
			m.closePanel()
		case "enter":
			if len(panel.actions) > 0 {
				return m.chooseSelected(panel.actions[panel.index])
			}
		default:
			panel.index = moveTUIIndex(panel.index, len(panel.actions), key)
		}
		return nil
	}
	switch key {
	case "tab", "right":
		return m.switchTab((m.tab + 1) % tuiTab(len(tabNames)))
	case "shift+tab", "left":
		return m.switchTab((m.tab + tuiTab(len(tabNames)) - 1) % tuiTab(len(tabNames)))
	}
	if key == "o" || key == "a" || key == "s" {
		if !m.status.setUp() {
			return nil
		}
		action := homeActions(m.status)[strings.Index("oas", key)]
		return m.chooseSelected(action)
	}
	if m.tab == agentsTab && m.status.Server != "running" {
		if key == "enter" {
			m.addAgent()
		}
		return nil
	}
	actions := m.normalActions()
	i := m.index[m.tab]
	if len(actions) == 0 {
		return nil
	}
	a := actions[i]
	if m.tab == pluginsTab {
		switch key {
		case " ":
			return m.setAction(pluginToggle(a))
		case "enter":
			return m.setAction(tuiAction{ID: "configure", Label: "Configure " + a.Label, Argv: []string{"plugin", "configure", a.Label}})
		}
	} else if key == "enter" {
		return m.chooseSelected(a)
	}
	m.index[m.tab] = moveTUIIndex(i, len(actions), key)
	return nil
}

func moveTUIIndex(index, count int, key string) int {
	switch key {
	case "up", "k":
		return max(0, index-1)
	case "down", "j":
		return min(max(0, count-1), index+1)
	}
	return index
}

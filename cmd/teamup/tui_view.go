package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/charmbracelet/x/ansi"
)

const menuKeys = "↑↓ move · Enter choose · Tab next tab · ? keys · q quit"

func (m *tuiModel) View() string {
	if m.status.RootRefusal != nil {
		return m.status.RootRefusal.Error() + "\n"
	}
	if m.width < 40 || m.height < 10 {
		return ansi.Truncate("Make the terminal larger (40×10)", m.width, "")
	}

	bodyHeight := m.height - 6
	body := m.body(bodyHeight)
	for len(body) < bodyHeight {
		body = append(body, "")
	}
	rule := strings.Repeat("─", m.width)
	lines := []string{m.statusLine(), rule, m.tabsLine(), rule}
	lines = append(lines, body[:bodyHeight]...)
	keys := menuKeys
	if m.width < 80 {
		keys = "? keys · q quit"
	}
	lines = append(lines, rule, keys)
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, m.width, "…")
	}
	return strings.Join(lines, "\n")
}

func (m *tuiModel) style(s, code string) string {
	if m.noColor || s == "" || code == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func tuiSingleLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, ansi.Strip(s))
}

func tuiFit(s string, width int) string {
	s = ansi.Truncate(s, width, "…")
	return s + strings.Repeat(" ", max(0, width-ansi.StringWidth(s)))
}

func (m *tuiModel) statusLine() string {
	left := "Teamup · " + tuiSingleLine(filepath.Base(m.status.ProjectPath))
	state, color := "? Can't tell if the room is running", ""
	address := ""
	switch {
	case !m.status.setUp():
		state = "Not set up"
	case m.status.Server == "running":
		state, color = "● Running", "32"
		if host, ok := strings.CutPrefix(m.status.WebUI, "http://"); ok {
			address = "   " + strings.TrimSuffix(host, "/")
		}
	case m.status.Server == "stopped":
		state, color = "○ Stopped", "33"
	case m.status.Server == "starting":
		state, color = "◌ Starting…", "33"
	case m.status.Server == "stopping":
		state = "◌ Stopping…"
	}
	if m.width < 80 && ansi.StringWidth(left+state+address)+2 > m.width {
		address = ""
	}
	left = tuiFit(left, max(0, m.width-2-ansi.StringWidth(state+address)))
	return left + "  " + m.style(state, color) + address
}

func (m *tuiModel) tabsLine() string {
	if m.width < 80 {
		return "‹ " + m.style(tabNames[m.tab], "1") + " ›"
	}
	tabs := tabNames
	tabs[m.tab] = m.style("["+tabs[m.tab]+"]", "1")
	return strings.Join(tabs[:], "   ")
}

func (m *tuiModel) body(height int) []string {
	if m.showHelp {
		if height < 9 {
			return []string{
				"Tab/⇧Tab/←→ tabs · 1–4 go to a tab",
				"↑↓/kj move · Enter choose · Space toggle",
				"o open · a add · s start/stop or skip",
				"Esc back · ? keys · q quit · Ctrl+C cancel",
			}
		}
		return []string{
			"Tab / Shift+Tab, → / ←   change tabs",
			"1–4   Home, Agents, Plugins, Help",
			"↑ / ↓, k / j   move",
			"Enter   choose",
			"Space   toggle a plugin or setup tool",
			"o / a / s   open, add, start or stop",
			"Esc   close panel, form or output",
			"?   keys   ·   q   quit outside forms",
			"Ctrl+C   cancel command or quit",
		}
	}
	switch m.screen {
	case screenSetup, screenSummary:
		lines, _ := m.setupLines()
		return lines[m.setupOffset:]
	case screenSelect:
		return m.panelLines(height)
	case screenForm, screenTypedConfirm:
		prompt := m.input.Placeholder
		if m.screen == screenTypedConfirm {
			prompt = "This removes Teamup from this project. Type yes to continue."
			if m.action.ID == "plugin-disable" {
				prompt = "Turning off the session manager stops its owned controllers. Type yes to continue."
			}
		}
		lines := tuiWrap(prompt, m.width-4)
		n := min(len(lines), max(0, height-1))
		input := m.input.View()
		if m.noColor {
			input = ansi.Strip(input)
		}
		return append(lines[:n], input)
	case screenConfirm, screenOutput, screenResult:
		heading, lines := m.commandLines()
		return append([]string{heading}, lines[m.outputOffset:]...)
	}
	return m.tabLines(m.width, height)
}

func (m *tuiModel) tabLines(width, height int) []string {
	offset := m.offset[m.tab]
	switch m.tab {
	case homeTab:
		lines, _ := m.homeLines()
		return lines[offset:]
	case agentsTab:
		if m.status.Server != "running" {
			return []string{"Agents show while the room is running.", marker(true) + addAgentRow}
		}
		if m.agentsError != "" {
			return []string{tuiSingleLine(m.agentsError)}
		}
		rows, _ := m.agentLines(width)
		heading := m.agentLine("", "Name", "State", "Model", width, false)
		if len(m.agents) == 0 {
			heading = "No agents yet."
		}
		return append([]string{heading}, rows[offset:min(len(rows), offset+height-1)]...)
	case pluginsTab:
		if m.pluginsError != "" {
			return []string{tuiSingleLine(m.pluginsError)}
		}
		if len(m.plugins) == 0 {
			return []string{"No plugins installed."}
		}
		var lines []string
		for i, plugin := range m.plugins {
			state := "Off"
			if plugin.Enabled {
				state = "On"
			}
			lines = append(lines, marker(i == m.index[pluginsTab])+tuiFit(tuiSingleLine(plugin.Label), min(42, width-9))+"   "+state)
		}
		return lines[offset:]
	case helpTab:
		lines, _ := m.helpLines()
		return lines[offset:]
	}
	return nil
}

func marker(selected bool) string {
	if selected {
		return "▸ "
	}
	return "  "
}

func (m *tuiModel) actionLines(a tuiAction, selected bool, shortcut string, width int) []string {
	label := tuiSingleLine(a.Label)
	if a.Destructive && a.ID == "destroy" {
		label = m.style(label, "31")
	}
	label = marker(selected) + label
	reason := tuiSingleLine(a.DisabledReason)
	if reason == "" {
		reason = tuiSingleLine(a.Detail)
	}
	if reason != "" && (m.width < 80 || ansi.StringWidth(label+reason+shortcut)+5 > width) {
		return []string{actionShortcut(label, shortcut, width), "    " + m.style(reason, "2")}
	}
	if reason != "" {
		label += "   " + m.style(reason, "2")
	}
	return []string{actionShortcut(label, shortcut, width)}
}

func actionShortcut(label, shortcut string, width int) string {
	if shortcut == "" {
		return label
	}
	col := min(width, max(42, ansi.StringWidth(label)+3))
	return tuiFit(label, col-2) + " " + shortcut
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

func (m *tuiModel) homeLines() ([]string, int) {
	lines := []string{}
	selected := 0
	for i, a := range homeActions(m.status) {
		if i == m.index[homeTab] {
			selected = len(lines)
		}
		lines = append(lines, m.actionLines(a, i == m.index[homeTab], "oas"[i:i+1], m.width)...)
	}
	lines = append(lines, "")
	if m.status.Server != "running" {
		return append(lines, "Agents   Shown while the room is running."), selected
	}
	if m.agentsError != "" {
		return append(lines, tuiSingleLine(m.agentsError)), selected
	}
	online, needs := 0, 0
	for _, a := range m.agents {
		if a.Online {
			online++
		}
		if a.State == "Needs you" {
			needs++
		}
	}

	lines = append(lines, agentCountLine(online, needs))
	if m.height < 20 {
		return lines, selected
	}
	if len(m.agents) == 0 {
		return append(lines, "  No agents yet. Add one with a."), selected
	}
	ranked := append([]tuiAction(nil), m.agents...)
	rank := func(a tuiAction) int {
		switch a.State {
		case "Needs you":
			return 0
		case "Working":
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if rank(ranked[i]) != rank(ranked[j]) {
			return rank(ranked[i]) < rank(ranked[j])
		}
		return strings.ToLower(ranked[i].Label) < strings.ToLower(ranked[j].Label)
	})
	for _, a := range ranked[:min(len(ranked), 5)] {
		lines = append(lines, m.agentLine("  ", a.Label, a.Detail, a.Model, m.width, true))
	}
	if len(ranked) > 5 {
		lines = append(lines, fmt.Sprintf("  … %d more in Agents", len(ranked)-5))
	}
	return lines, selected
}

func (m *tuiModel) helpLines() ([]string, int) {
	var lines []string
	selected := 0
	for i, a := range m.normalActions() {
		if a.Destructive {
			lines = append(lines, "")
		}
		if i == m.index[helpTab] {
			selected = len(lines)
		}
		lines = append(lines, m.actionLines(a, i == m.index[helpTab], "", m.width)...)
	}
	return lines, selected
}

func (m *tuiModel) agentLine(prefix, name, state, model string, width int, data bool) string {
	if prefix == "" {
		prefix = "  "
	}
	nameWidth, stateWidth := min(27, width/3), min(20, width/3)
	line := prefix + tuiFit(tuiSingleLine(name), nameWidth) + "  "
	state = ansi.Truncate(tuiSingleLine(state), stateWidth, "…")
	if m.width >= 80 {
		state = tuiFit(state, stateWidth)
	}
	if data && strings.HasPrefix(state, "Needs you") {
		state = m.style(state, "31")
	}
	line += state
	if m.width >= 80 && model != "" {
		model = ansi.Truncate(tuiSingleLine(model), min(19, width/4), "…")
		if data {
			model = m.style(model, "2")
		}
		line += "  " + model
	}
	return line
}

func (m *tuiModel) agentLines(width int) ([]string, int) {
	lines := make([]string, 0, len(m.agents)+1)
	for i, a := range m.agents {
		lines = append(lines, m.agentLine(marker(i == m.index[agentsTab]), a.Label, a.Detail, a.Model, width, true))
	}
	lines = append(lines, marker(m.index[agentsTab] == len(m.agents))+addAgentRow)
	return lines, m.index[agentsTab]
}

func (m *tuiModel) setupLines() ([]string, int) {
	heading := "Setup guide"
	if m.screen == screenSummary {
		heading = "Setup summary"
	}
	lines := []string{heading, ""}
	for i, step := range m.setup {
		mark, reason := "·", ""
		switch {
		case step.state == setupCompleted:
			mark = "✓"
		case step.state == setupUnavailable:
			mark = "–"
			reason = m.style(fmt.Sprintf("   needs step %d", m.missingSetupStep()), "2")
		case step.state == setupSkipped || step.state == setupFailed:
			mark = "–"
		case i == m.setupIndex:
			mark = "→"
		}
		lines = append(lines, mark+" "+step.label+reason)
	}
	if m.screen == screenSummary {
		return append(lines, "", "Enter: continue"), 0
	}
	selected := m.setupIndex + 2
	if m.setupIndex == 2 {
		lines = append(lines, "", "Space toggles detected tools:")
		for i, h := range m.harnesses {
			mark, reason := "[ ] ", ""
			if !h.available {
				reason = " · not found on this machine"
			} else if h.selected {
				mark = "[x] "
			}
			if i == m.harnessIndex {
				selected = len(lines)
			}
			lines = append(lines, marker(i == m.harnessIndex)+mark+h.id+m.style(reason, "2"))
		}
	}
	return append(lines, "", "Enter next · s skip"), selected
}

func (m *tuiModel) sidePanel() bool {
	return m.width >= 100 && m.tab == agentsTab && len(m.panels) > 0 && m.panels[0].purpose == "worker-action"
}

func (m *tuiModel) panelWidth() int { return max(33, m.width/3) }

func (m *tuiModel) panelContent(width int) ([]string, int) {
	panel := m.panels[len(m.panels)-1]
	var rows []string
	selected := 0
	for i, a := range panel.actions {
		if i == panel.index {
			selected = len(rows)
		}
		rows = append(rows, m.actionLines(a, i == panel.index, "", width)...)
	}
	return rows, selected
}

func (m *tuiModel) panelLines(height int) []string {
	panel := m.panels[len(m.panels)-1]
	if !m.sidePanel() {
		lines, _ := m.panelContent(m.width)
		return append([]string{tuiSingleLine(panel.title)}, lines[panel.offset:]...)
	}
	right := m.panelWidth()
	left := m.width - right - 1
	table := m.tabLines(left, height)
	lines, _ := m.panelContent(right - 4)
	border := strings.Repeat("─", right-2)
	framedRow := func(content string) string {
		return "│ " + tuiFit(content, right-4) + " │"
	}
	frame := []string{"┌" + border + "┐", framedRow(tuiSingleLine(panel.title))}
	for _, line := range lines[panel.offset:min(len(lines), panel.offset+height-3)] {
		frame = append(frame, framedRow(line))
	}
	frame = append(frame, "└"+border+"┘")

	rows := max(len(table), len(frame))
	out := make([]string, 0, rows)
	for i := range rows {
		row := ""
		if i < len(table) {
			row = table[i]
		}
		if i < len(frame) {
			row = tuiFit(row, left) + " " + frame[i]
		}
		out = append(out, row)
	}
	return out
}

func tuiWrap(text string, width int) []string {
	text = strings.ReplaceAll(ansi.Strip(text), "\r\n", "\n")
	text = strings.Map(func(r rune) rune {
		switch r {
		case '\t':
			return ' '
		case '\n':
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
	return strings.Split(ansi.Hardwrap(ansi.Wordwrap(text, width, ""), width, true), "\n")
}

func (m *tuiModel) commandLines() (string, []string) {
	heading, text := "Running — Ctrl+C cancels", m.output.String()
	switch m.screen {
	case screenConfirm:
		heading = "Confirm command"
		text = quoteArgv(m.executable, m.action.Argv) + "\n\nEnter or y: run · Esc: back"
	case screenResult:
		heading = m.result
	}
	return heading, tuiWrap(text, max(1, m.width))
}

func keepTUIVisible(offset, selected, count, capacity int) int {
	capacity = max(1, capacity)
	offset = min(max(0, count-capacity), offset)
	if selected < offset {
		return selected
	}
	if selected >= offset+capacity {
		return selected - capacity + 1
	}
	return offset
}

func (m *tuiModel) keepSelectionVisible() {
	if m.height < 10 || m.width < 40 {
		return
	}
	height := m.height - 6
	i := m.index[m.tab]
	switch m.tab {
	case homeTab:
		lines, row := m.homeLines()
		if i == len(homeActions(m.status))-1 {
			m.offset[m.tab] = min(row, max(m.offset[m.tab], len(lines)-height))
		}
		m.offset[m.tab] = keepTUIVisible(m.offset[m.tab], row, len(lines), height)
	case agentsTab:
		m.offset[m.tab] = keepTUIVisible(m.offset[m.tab], i, len(m.agents)+1, height-1)
	case pluginsTab:
		m.offset[m.tab] = keepTUIVisible(m.offset[m.tab], i, len(m.plugins), height)
	case helpTab:
		lines, row := m.helpLines()
		m.offset[m.tab] = keepTUIVisible(m.offset[m.tab], row, len(lines), height)
	}
	switch m.screen {
	case screenSummary:
		lines, _ := m.setupLines()
		m.setupOffset = min(m.setupOffset, max(0, len(lines)-height))
	case screenSetup:
		lines, row := m.setupLines()
		m.setupOffset = keepTUIVisible(m.setupOffset, row, len(lines), height)
	case screenSelect:
		panel := &m.panels[len(m.panels)-1]
		width, slots := m.width, height-1
		if m.sidePanel() {
			width, slots = m.panelWidth()-4, height-3
		}
		lines, row := m.panelContent(width)
		panel.offset = keepTUIVisible(panel.offset, row, len(lines), slots)
	case screenConfirm, screenOutput, screenResult:
		_, lines := m.commandLines()
		last := max(0, len(lines)-height+1)
		if m.screen != screenConfirm && m.followOutput {
			m.outputOffset = last
		} else {
			m.outputOffset = min(m.outputOffset, last)
		}
	}
}

func (m *tuiModel) scrollOutput(key string) tea.Cmd {
	switch key {
	case "up", "k":
		m.followOutput = false
		m.outputOffset = max(0, m.outputOffset-1)
	case "down", "j":
		m.followOutput = false
		m.outputOffset++
	}
	return nil
}

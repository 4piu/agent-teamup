package main

import (
	"path/filepath"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

const tuiKeys = "↑↓ select   Enter change   ←→ tabs   Esc back   q quit"

func (m *tuiModel) bodyHeight() int { return max(1, m.height-6) }

func (m *tuiModel) helpWidth() int {
	if m.width < 100 || (m.dialog != nil && (m.dialog.kind == "confirm" || m.dialog.kind == "details")) {
		return 0
	}
	return max(30, m.width/3)
}

func (m *tuiModel) bodyWidth() int {
	if side := m.helpWidth(); side != 0 {
		return m.width - side - 1
	}
	return m.width
}

func (m *tuiModel) View() string {
	if m.status.RootRefusal != nil {
		return m.status.RootRefusal.Error() + "\n"
	}
	if m.width < 40 || m.height < 10 {
		return ansi.Truncate("Make the terminal larger (40×10)", max(0, m.width), "…")
	}
	rule := strings.Repeat("─", m.width)
	top, bottom := rule, rule
	if side := m.helpWidth(); side != 0 {
		left := strings.Repeat("─", m.width-side-1)
		right := strings.Repeat("─", side)
		top, bottom = left+"┬"+right, left+"┴"+right
	}
	lines := []string{m.statusLine(), rule, m.tabsLine(), top}
	body := m.body()
	for len(body) < m.bodyHeight() {
		body = append(body, "")
	}
	keys := tuiKeys
	if m.width < 60 {
		keys = "Enter change · q quit"
	}
	if m.details != "" {
		keys += "   d details"
	}
	if m.dialog != nil {
		switch m.dialog.kind {
		case "edit":
			keys = "Enter save · Esc cancel"
		case "pick":
			keys = "Enter choose · Esc cancel"
			if len(m.dialog.emptyText) != 0 {
				keys = "Esc back"
				if m.emptyPickerLastOffset(m.emptyPickerLines(m.bodyWidth())) > 0 {
					keys = "↑↓ scroll · Esc back"
				}
			}
		case "confirm":
			keys = "Esc back"
			if m.confirmationFits(m.dialog.title) {
				keys = "←→ select · Enter choose · Esc back"
			}
		case "details":
			keys = "↑↓ scroll · Esc back"
		}
	} else if m.result != "" {
		keys = tuiSingleLine(m.result)
		if m.details != "" {
			const hint = "   d details"
			keys = ansi.Truncate(keys, m.width-ansi.StringWidth(hint), "…") + hint
		}
	} else if m.cancel != nil {
		progress := m.command.progress
		if progress == "" {
			progress = m.command.verb
		}
		keys = []string{"|", "/", "-", `\`}[m.spinner%4] + " " + tuiSingleLine(progress) + "…"
	}
	lines = append(lines, body[:m.bodyHeight()]...)
	lines = append(lines, bottom, keys)
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, m.width, "…")
		if !m.noColor {
			// The terminal may paint only the changed lines. A wrapped style
			// must never carry into another row or the next paint.
			lines[i] += "\x1b[0m"
		}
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
	if width <= 0 {
		return ""
	}
	s = ansi.Truncate(s, width, "…")
	return s + strings.Repeat(" ", max(0, width-ansi.StringWidth(s)))
}

func (m *tuiModel) statusLine() string {
	state, colour := tuiState(m.roomState())
	right := m.style(state, colour)
	if m.data.web.State == "running" {
		right += "  " + tuiSingleLine(m.data.web.Listen)
	}
	right = ansi.Truncate(right, max(1, m.width-9), "…")
	left := tuiFit("Teamup · "+tuiSingleLine(filepath.Base(m.cwd)), m.width-ansi.StringWidth(right)-1)
	return left + " " + right
}

func (m *tuiModel) tabsLine() string {
	if m.width < 80 {
		return "‹ " + m.style(tabNames[m.tab], "1") + " ›"
	}
	tabs := tabNames
	tabs[m.tab] = m.style("["+tabs[m.tab]+"]", "1")
	return strings.Join(tabs[:], "   ")
}

func (m *tuiModel) confirmationLines(title string) []string {
	return tuiWrap(tuiSingleLine(title), min(65, m.width)-4)
}

func (m *tuiModel) confirmationFits(title string) bool {
	return m.width >= 40 && m.height >= 10 && len(m.confirmationLines(title))+3 <= m.bodyHeight()
}

func (m *tuiModel) rowSpace(reserved int) int {
	space := m.bodyHeight() - reserved
	if m.pageTitle() != "" && space > 1 {
		space--
	}
	return max(1, space)
}

func (m *tuiModel) bottomHelp(help []string) []string {
	if m.helpWidth() != 0 || len(help) == 0 {
		return nil
	}
	bottom := tuiWrap(strings.Join(help, " · "), m.width)
	limit := 2
	if m.tab == pluginsTab && m.pluginID != "" {
		limit = max(limit, m.bodyHeight()-3)
	}
	if len(bottom) > limit {
		bottom = bottom[:limit]
		bottom[limit-1] = ansi.Truncate(bottom[limit-1]+"…", m.width, "…")
	}
	for i, line := range bottom {
		title := strings.TrimPrefix(line, help[0])
		if i == 0 && title != line {
			bottom[i] = m.style(help[0], "1") + m.style(title, "2")
		} else {
			bottom[i] = m.style(line, "2")
		}
	}
	return bottom
}

func (m *tuiModel) rowScrollLimit(row tuiRow) int {
	if len(row.continuation) == 0 {
		return 0
	}
	return max(0, 1+len(row.continuation)-m.rowSpace(len(m.bottomHelp(m.rowHelp(row)))))
}

func (m *tuiModel) body() []string {
	height := m.bodyHeight()
	if m.dialog != nil {
		switch m.dialog.kind {
		case "confirm":
			if !m.confirmationFits(m.dialog.title) {
				return []string{"Make the terminal larger."}
			}
			width := min(65, m.width)
			text := m.confirmationLines(m.dialog.title)
			no, yes := "[No]", "[Yes]"
			if m.dialog.index == 0 {
				no = "> " + no
			} else {
				yes = "> " + yes
			}
			box := tuiBox(append(text, no+"  "+yes), width)
			pad := strings.Repeat(" ", (m.width-width)/2)
			lines := make([]string, max(0, (height-len(box))/2))
			for _, line := range box {
				lines = append(lines, pad+line)
			}
			return lines
		case "details":
			lines := m.detailLines()
			return lines[min(m.detailOffset, len(lines)):]
		}
	}
	rows := m.rows()
	index := m.rowIndex(rows)
	var selected tuiRow
	if index >= 0 {
		selected = rows[index]
	}
	help := m.rowHelp(selected)
	if m.alternate && selected.alternate != nil {
		help = []string{tuiSingleLine(selected.name), "Install the available plugin update."}
	}
	side := m.helpWidth()
	width := m.bodyWidth()
	var bottom, inline []string
	if m.dialog != nil {
		inline = m.inlineDialog(width, height)
	} else {
		bottom = m.bottomHelp(help)
	}
	title := m.pageTitle()
	space := m.rowSpace(len(bottom) + len(inline))
	rowOffsets := make([]int, len(rows)+1)
	for i, row := range rows {
		rowOffsets[i+1] = rowOffsets[i] + 1 + len(row.continuation)
	}
	offset := max(0, min(m.offset[m.tab], rowOffsets[len(rows)]-space))
	if index >= 0 {
		start := rowOffsets[index]
		end := rowOffsets[index+1]
		if end-start > space {
			m.rowScroll = min(m.rowScroll, end-start-space)
			offset = start + m.rowScroll
		} else {
			m.rowScroll = 0
			offset = min(start, max(offset, end-space))
		}
	}
	m.offset[m.tab] = offset
	labelWidth := 0
	for _, row := range rows {
		if !row.heading {
			labelWidth = max(labelWidth, ansi.StringWidth(tuiSingleLine(row.name)))
		}
	}
	labelWidth = min(labelWidth, max(1, width/2-4))
	lines := make([]string, 0, height)
	if title != "" && height-len(bottom)-len(inline) > 1 {
		lines = append(lines, m.style(tuiSingleLine(title), "1"))
	}
	for i, row := range rows {
		start := rowOffsets[i] - offset
		if start >= space {
			break
		}
		if start >= 0 {
			lines = append(lines, m.rowLine(row, i == index, labelWidth, width))
			if i == index {
				lines = append(lines, inline...)
			}
		}
		for j := max(0, -start-1); j < min(len(row.continuation), space-start-1); j++ {
			value := tuiSingleLine(row.continuation[j])
			indent := labelWidth + 4
			prefix := strings.Repeat(" ", indent)
			if i == index && start+j+1 == 0 {
				prefix = "> " + prefix[2:]
			}
			lines = append(lines, prefix+ansi.Truncate(value, max(1, width-indent), "…"))
		}
	}
	for len(lines) < height-len(bottom) {
		lines = append(lines, "")
	}
	lines = append(lines, bottom...)
	if side > 0 {
		var panel []string
		for i, part := range help {
			code := "2"
			if i == 0 {
				code = "1"
			}
			for _, line := range tuiWrap(part, side-2) {
				panel = append(panel, m.style(line, code))
			}
		}
		for i, line := range lines {
			lines[i] = tuiFit(line, width) + "│"
			if i < len(panel) {
				lines[i] += " " + panel[i]
			}
		}
	}
	return lines
}

func (m *tuiModel) rowLine(row tuiRow, selected bool, nameWidth, width int) string {
	marker := "  "
	if selected {
		marker = "> "
	}
	name, value, suffix := tuiSingleLine(row.name), tuiSingleLine(row.value), tuiSingleLine(row.suffix)
	if row.heading || name == "" {
		return marker + m.style(name+value, row.colour)
	}
	if row.id == "remove-project" {
		name = m.style(name, row.colour)
	}
	name = tuiFit(name, nameWidth)
	if !row.action && value == "" && suffix == "" {
		value = "Not set"
		row.colour = "2"
	}
	if row.action && (value != "" || suffix != "") {
		suffix += " "
	}
	if row.disabled != "" {
		name = m.style(name, "2")
		if row.action {
			suffix += "›"
		}
		value = m.style(value+suffix, "2")
	} else {
		if row.action {
			suffix += m.style("›", row.colour)
		}
		value = m.style(value, row.colour) + suffix
	}
	if row.alternate != nil {
		label := tuiSingleLine(row.alternateLabel)
		if selected && m.alternate {
			marker = "  "
			label = "> " + label
		}
		value += "  " + label
	}
	return marker + name + "  " + ansi.Truncate(value, max(1, width-nameWidth-4), "…")
}

func (m *tuiModel) rowHelp(row tuiRow) []string {
	if row.name == "" {
		return nil
	}
	if row.heading {
		name := strings.TrimLeft(tuiSingleLine(row.name), "►▼ ")
		return []string{name, "Enter opens or folds this group."}
	}
	help := []string{tuiSingleLine(row.name)}
	extra := []string{row.meaning}
	if m.tab == pluginsTab && strings.HasPrefix(row.id, "setting:") {
		if row.defaultValue != "" {
			extra = append(extra, "Default: "+row.defaultValue+".")
		}
		extra = append(extra, row.allowed)
	} else {
		extra = append(extra, row.allowed)
		if row.defaultValue != "" {
			extra = append(extra, "Default: "+row.defaultValue)
		}
	}
	if row.nextStart {
		extra = append(extra, "Applies at next start")
	}
	extra = append(extra, row.disabled)
	for _, line := range extra {
		if line != "" {
			help = append(help, tuiSingleLine(line))
		}
	}
	return help
}

func (m *tuiModel) inlineDialog(width, height int) []string {
	switch d := m.dialog; d.kind {
	case "edit":
		return []string{tuiFit("["+m.input.View()+"]", width)}
	case "pick":
		if len(d.emptyText) > 0 {
			lines := m.emptyPickerLines(width)
			start := min(d.index, m.emptyPickerLastOffset(lines))
			return lines[start:min(len(lines), start+max(0, height-1))]
		}
		count := max(1, min(len(d.options), height-3))
		start := max(0, min(d.index-count+1, len(d.options)-count))
		lines := []string{}
		for i := start; i < min(start+count, len(d.options)); i++ {
			marker := "  "
			if i == d.index {
				marker = "> "
			}
			label := tuiSingleLine(d.options[i].label)
			if i == d.current {
				label += "  ●"
			}
			if d.options[i].hint != "" {
				label += "  " + m.style(tuiSingleLine(d.options[i].hint), "2")
			}
			lines = append(lines, marker+label)
		}
		return tuiBox(lines, min(width, 58))
	}
	return nil
}

func (m *tuiModel) emptyPickerLines(width int) []string {
	var lines []string
	for _, paragraph := range m.dialog.emptyText {
		lines = append(lines, tuiWrap(tuiSingleLine(paragraph), width)...)
	}
	return lines
}

func (m *tuiModel) emptyPickerLastOffset(lines []string) int {
	return max(0, len(lines)-(m.bodyHeight()-1))
}

func tuiBox(lines []string, width int) []string {
	box := []string{"┌" + strings.Repeat("─", width-2) + "┐"}
	for _, line := range lines {
		box = append(box, "│ "+tuiFit(line, width-4)+" │")
	}
	return append(box, "└"+strings.Repeat("─", width-2)+"┘")
}

func tuiWrap(s string, width int) []string {
	if s == "" {
		return nil
	}
	return strings.Split(ansi.Hardwrap(ansi.Wordwrap(s, width, ""), width, true), "\n")
}

func (m *tuiModel) detailLines() []string {
	var lines []string
	for _, line := range strings.Split(m.details, "\n") {
		if line == "" {
			lines = append(lines, "")
			continue
		}
		for _, wrapped := range tuiWrap(tuiSingleLine(line), m.width) {
			lines = append(lines, m.style(wrapped, "2"))
		}
	}
	return lines
}

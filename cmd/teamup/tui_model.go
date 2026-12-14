package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/colorprofile"
)

type tuiTab int

const (
	roomTab tuiTab = iota
	agentsTab
	settingsTab
	pluginsTab
	helpTab
)

var tabNames = [...]string{"Room", "Agents", "Settings", "Plugins", "Help"}

type tuiRow struct {
	id, name, value, suffix, meaning, allowed, defaultValue, disabled, colour string
	continuation                                                              []string
	action, nextStart, heading                                                bool
	enter                                                                     func() tea.Cmd
	alternate                                                                 func() tea.Cmd
	alternateLabel                                                            string
}

func tuiPendingRow(id, name string) tuiRow {
	return tuiRow{id: id, name: name, value: "…"}
}

type tuiCommand struct {
	verb, progress, result string
	args, env              []string
	run                    func(context.Context) tuiCommandResult
	finish                 func()
	fail                   func(string) string
	refreshFailure         string
}

type tuiChoice struct {
	label, value, hint string
}

type tuiDialog struct {
	kind, title    string
	options        []tuiChoice
	emptyText      []string
	index, current int
	accept         func(string) tea.Cmd
	back           func()
}

type tuiModel struct {
	executable, cwd                            string
	status                                     tuiStatus
	data                                       tuiSnapshot
	tab                                        tuiTab
	selected                                   [len(tabNames)]string
	offset                                     [len(tabNames)]int
	rowScroll                                  int
	groups                                     map[string]bool
	agentID, agentRow                          string
	pluginID, pluginRow                        string
	connecting                                 bool
	creation                                   *tuiCreation
	alternate                                  bool
	input                                      textinput.Model
	dialog                                     *tuiDialog
	command                                    tuiCommand
	cancel                                     context.CancelFunc
	cancelled, destroyed, noColor, hideBrowser bool
	quitAfterCommand                           bool
	result, details                            string
	detailOffset                               int
	width, height                              int
	generation                                 uint64
	refreshing, refreshAgain                   bool
	inspectHelpRoom                            func(context.Context, string) (bool, error)
	helpCheck                                  tuiUpdateCheck
	helpCheckSequence                          uint64
	firstReads                                 tuiReadSection
	firstHistories                             int
	awaitingSettingsRefresh                    bool
	settingsProblems                           []string
	spinner, busyUntil                         int
}

func newTUIModel(executable string) *tuiModel {
	cwd, _ := os.Getwd()
	status := inspectTUIStatus(cwd)
	_, noColor := os.LookupEnv("NO_COLOR")
	return &tuiModel{
		executable: executable, cwd: status.ProjectPath, status: status,
		width: 100, height: 30, input: textinput.New(),
		firstReads:      tuiReadRoom | tuiReadWeb | tuiReadConfig | tuiReadAgents | tuiReadPlugins | tuiReadVersion | tuiReadHosts | tuiReadPluginStatus,
		noColor:         noColor || colorprofile.Detect(os.Stdout, os.Environ()) == colorprofile.NoTTY,
		inspectHelpRoom: inspectHelpRoomRunning,
		hideBrowser:     tuiHideBrowser(), groups: map[string]bool{"Room": true},
	}
}

type tuiRefreshTick struct{}
type tuiSpinnerTick uint64
type tuiCommandResult struct {
	output, stderr, reason string
	notice                 string
	settingsProblems       []string
	updateCheck            *tuiUpdateCheck
	err                    error
}

func tuiTick() tea.Cmd {
	return tea.Tick(5*time.Second, func(time.Time) tea.Msg { return tuiRefreshTick{} })
}

func tuiSpin(generation uint64) tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return tuiSpinnerTick(generation) })
}

func (m *tuiModel) Init() tea.Cmd {
	m.refreshing = true
	return tea.Batch(
		m.firstRead(tuiReadRoom, tuiSnapshot{}, readTUIRoom),
		m.firstRead(tuiReadWeb, tuiSnapshot{}, readTUIWeb),
		m.firstRead(tuiReadConfig, tuiSnapshot{}, readTUIConfig),
		m.firstRead(tuiReadVersion, tuiSnapshot{}, readTUIVersion),
		m.firstRead(tuiReadPlugins, tuiSnapshot{}, readTUIPluginList),
		tuiTick(),
	)
}

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tuiFirstRead, tuiFirstHistory, tuiSnapshot:
		if m.dialog != nil {
			defer m.closeDialogWhenViewChanges(m.dialog, m.readView())
		}
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.dialog != nil && m.dialog.kind == "confirm" && !m.confirmationFits(m.dialog.title) {
			m.dialog.index = 0
		}
		m.resizeInput()
	case tuiRefreshTick:
		if m.tab == roomTab || m.tab == agentsTab {
			return m, tea.Batch(tuiTick(), m.requestRefresh())
		}
		return m, tuiTick()
	case tuiFirstRead:
		return m, m.applyFirstRead(msg)
	case tuiFirstHistory:
		return m, m.applyFirstHistory(msg)
	case tuiSnapshot:
		m.refreshing = false
		m.applyHelpStatus(&msg)
		m.data = msg
		if msg.pluginsErr == nil && m.pluginID != "" && m.currentPlugin() == nil {
			m.pluginID, m.pluginRow = "", ""
		}
		if msg.configErr == nil && !m.settingsEdited() {
			m.settingsProblems = nil
		}
		if msg.afterSettingsSave {
			m.awaitingSettingsRefresh = false
			m.finishCommand(tuiCommandResult{})
			if msg.configErr != nil {
				m.result = m.command.refreshFailure + ": " + tuiReason(msg.configErr.Error(), msg.configErr)
				m.details = msg.configErr.Error()
			}
			if m.quitAfterCommand {
				return m, tea.Quit
			}
		}
		if m.alternate {
			rows := m.rows()
			index := m.rowIndex(rows)
			m.alternate = index >= 0 && rows[index].id == *m.selection() && rows[index].alternate != nil
		}
		if msg.agentsErr == nil && msg.room.State == "running" && m.agentID != "" && m.currentAgent() == nil {
			m.agentID, m.agentRow = "", ""
		}
		if m.refreshAgain {
			m.refreshAgain = false
			return m, m.requestRefresh()
		}
	case tuiSpinnerTick:
		if m.cancel != nil && uint64(msg) == m.generation {
			m.spinner++
			if m.spinner >= m.busyUntil {
				m.result = ""
			}
			return m, tuiSpin(m.generation)
		}
	case tuiCommandResult:
		return m, m.completed(msg)
	case tea.KeyMsg:
		return m, m.key(msg)
	}
	if m.dialog != nil && m.dialog.kind == "edit" {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *tuiModel) key(key tea.KeyMsg) tea.Cmd {
	k := key.String()
	if k == "ctrl+c" {
		if m.cancel == nil {
			return tea.Quit
		}
		m.cancelled = true
		m.cancel()
		return nil
	}
	if k == "q" && (m.dialog == nil || (m.dialog.kind != "edit" && m.dialog.kind != "pick")) {
		if m.cancel != nil {
			m.quitAfterCommand = true
			m.cancelled = true
			m.cancel()
			return nil
		}
		return tea.Quit
	}
	if m.width < 40 || m.height < 10 {
		if m.dialog != nil && k == "esc" {
			return m.dialogKey(key)
		}
		return nil
	}
	if m.dialog != nil {
		return m.dialogKey(key)
	}
	if k == "d" && m.details != "" {
		m.dialog = &tuiDialog{kind: "details"}
		m.detailOffset = 0
		return nil
	}
	m.result, m.details = "", ""
	rows := m.rows()
	index := m.rowIndex(rows)
	switch k {
	case "left", "right":
		delta := 1
		if k == "left" {
			delta = -1
		}
		m.tab = tuiTab((int(m.tab) + delta + len(tabNames)) % len(tabNames))
		m.rowScroll = 0
		m.alternate = false
		return m.requestRefresh()
	case "esc":
		m.back()
	case "up":
		if m.alternate {
			m.alternate = false
		} else if m.rowScroll > 0 {
			m.rowScroll--
		} else if index > 0 {
			previous := rows[index-1]
			m.selectRow(previous.id)
			m.rowScroll = m.rowScrollLimit(previous)
			m.alternate = previous.alternate != nil
		}
	case "down":
		if index >= 0 && m.rowScroll < m.rowScrollLimit(rows[index]) {
			m.rowScroll++
		} else if index >= 0 && rows[index].alternate != nil && !m.alternate {
			m.alternate = true
		} else if index >= 0 && index+1 < len(rows) {
			m.selectRow(rows[index+1].id)
			m.alternate = false
		}
	case "enter":
		if m.cancel != nil {
			m.showBusyNotice()
			return nil
		}
		if index >= 0 {
			row := rows[index]
			if row.alternate != nil && m.alternate {
				return row.alternate()
			} else if row.disabled != "" {
				m.result = row.disabled
			} else if row.enter != nil {
				return row.enter()
			}
		}
	}
	return nil
}

func (m *tuiModel) selection() *string {
	if m.tab == agentsTab && (m.agentID != "" || m.connecting || m.creation != nil) {
		return &m.agentRow
	}
	if m.tab == pluginsTab && m.pluginID != "" {
		return &m.pluginRow
	}
	return &m.selected[m.tab]
}

func (m *tuiModel) selectRow(id string) {
	*m.selection() = id
	m.rowScroll = 0
}

func (m *tuiModel) rowIndex(rows []tuiRow) int {
	for i, row := range rows {
		if row.id == *m.selection() {
			return i
		}
	}
	if len(rows) == 0 {
		return -1
	}
	return 0
}

func (m *tuiModel) edit(title, value string, accept func(string) tea.Cmd) tea.Cmd {
	m.dialog = &tuiDialog{kind: "edit", title: title, accept: accept}
	m.resizeInput()
	m.input.SetValue(value)
	m.input.CursorEnd()
	return m.input.Focus()
}

func (m *tuiModel) resizeInput() {
	width := m.width
	if side := m.helpWidth(); side > 0 {
		width -= side + 1
	}
	m.input.Width = max(1, width-6)
}

func (m *tuiModel) pick(title, current string, options []tuiChoice, accept func(string) tea.Cmd) tea.Cmd {
	m.dialog = &tuiDialog{kind: "pick", title: title, options: options, current: -1, accept: accept}
	for i, option := range options {
		if option.value == current {
			m.dialog.index, m.dialog.current = i, i
			break
		}
	}
	return nil
}

func (m *tuiModel) confirm(question string, accept func() tea.Cmd) tea.Cmd {
	m.dialog = &tuiDialog{kind: "confirm", title: question, accept: func(string) tea.Cmd { return accept() }}
	return nil
}

func (m *tuiModel) closeDialog() {
	m.dialog = nil
	m.input.Blur()
}

func (m *tuiModel) dialogKey(key tea.KeyMsg) tea.Cmd {
	d := m.dialog
	if key.String() == "esc" {
		if d.kind == "details" {
			m.result, m.details = "", ""
		}
		m.closeDialog()
		if d.back != nil {
			d.back()
		}
		return nil
	}
	switch d.kind {
	case "edit":
		if key.String() == "enter" {
			m.closeDialog()
			return d.accept(m.input.Value())
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(key)
		return cmd
	case "pick":
		if len(d.emptyText) != 0 {
			last := m.emptyPickerLastOffset(m.emptyPickerLines(m.bodyWidth()))
			offset := min(d.index, last)
			switch key.String() {
			case "up":
				d.index = max(0, offset-1)
			case "down":
				d.index = min(last, offset+1)
			}
			return nil
		}
		switch key.String() {
		case "up":
			d.index = max(0, d.index-1)
		case "down":
			d.index = min(max(0, len(d.options)-1), d.index+1)
		case "enter":
			if len(d.options) != 0 {
				m.closeDialog()
				return d.accept(d.options[d.index].value)
			}
		}
	case "confirm":
		if !m.confirmationFits(d.title) {
			return nil
		}
		switch key.String() {
		case "left":
			d.index = 0
		case "right":
			d.index = 1
		case "enter":
			m.closeDialog()
			if d.index == 1 {
				return d.accept("")
			}
		}
	case "details":
		switch key.String() {
		case "up":
			m.detailOffset = max(0, m.detailOffset-1)
		case "down":
			m.detailOffset = min(max(0, len(m.detailLines())-m.bodyHeight()), m.detailOffset+1)
		}
	}
	return nil
}

func (m *tuiModel) showBusyNotice() {
	m.result = "Still working on the last change."
	m.busyUntil = m.spinner + 8
}

func (m *tuiModel) invoke(verb, result string, args ...string) tea.Cmd {
	return m.start(tuiCommand{verb: verb, result: result, args: args})
}

func (m *tuiModel) start(command tuiCommand) tea.Cmd {
	if m.cancel != nil {
		m.showBusyNotice()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.command, m.cancel = command, cancel
	m.cancelled, m.result, m.details, m.spinner, m.busyUntil = false, "", "", 0, 0
	m.generation++
	executable, dir := m.executable, m.cwd
	return tea.Batch(tuiSpin(m.generation), func() tea.Msg {
		run := command.run
		if run == nil {
			run = func(ctx context.Context) tuiCommandResult {
				return tuiRun(ctx, executable, dir, command.args, command.env...)
			}
		}
		return run(ctx)
	})
}

func tuiRun(ctx context.Context, executable, dir string, args []string, env ...string) tuiCommandResult {
	child := exec.CommandContext(ctx, executable, args...)
	child.Dir, child.WaitDelay = dir, 2*time.Second
	if len(env) != 0 {
		child.Env = append(child.Environ(), env...)
	}
	prepareTUIChild(child)
	var output, diagnostic bytes.Buffer
	child.Stdout, child.Stderr = &output, &diagnostic
	err := child.Run()
	return tuiCommandResult{output: output.String(), stderr: diagnostic.String(), err: err}
}

func tuiReason(stderr string, err error) string {
	if text := strings.TrimSpace(stderr); text != "" {
		if i := strings.LastIndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
		return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "teamup:"))
	}
	if err != nil {
		var exit *exec.ExitError
		var path *os.PathError
		if errors.As(err, &exit) || errors.As(err, &path) {
			return "The command didn't finish."
		}
		return err.Error()
	}
	return ""
}

func (result tuiCommandResult) details() string {
	if result.output != "" && result.stderr != "" && !strings.HasSuffix(result.output, "\n") {
		return result.output + "\n" + result.stderr
	}
	return result.output + result.stderr
}

func (m *tuiModel) completed(result tuiCommandResult) tea.Cmd {
	if result.updateCheck != nil {
		m.helpCheck = *result.updateCheck
		m.helpCheckSequence++
		m.data.room.Updates = nil
	}
	if result.err == nil && result.notice == "" && m.command.refreshFailure != "" {
		m.awaitingSettingsRefresh = true
		return m.requestRefresh()
	}
	m.finishCommand(result)
	if m.destroyed || m.quitAfterCommand {
		return tea.Quit
	}
	return m.requestRefresh()
}

func (m *tuiModel) finishCommand(result tuiCommandResult) {
	command := m.command
	if m.cancel != nil {
		m.cancel()
	}
	m.cancel = nil
	switch {
	case m.cancelled && result.err != nil:
		m.result = "Cancelled."
	case result.err != nil:
		if len(result.settingsProblems) > 0 {
			m.settingsProblems = result.settingsProblems
		}
		reason := result.reason
		if reason == "" {
			reason = tuiReason(result.stderr, result.err)
		}
		m.result = "Couldn't " + strings.ToLower(command.verb) + ": " + reason
		if command.fail != nil {
			m.result = command.fail(reason)
		}
		m.details = result.details()
		if m.details == "" {
			m.details = reason
		}
	case result.notice != "":
		m.result = result.notice
	default:
		m.result = command.result
		if command.finish != nil {
			command.finish()
		}
	}
}

func (m *tuiModel) back() {
	if m.tab == pluginsTab {
		m.pluginID, m.pluginRow = "", ""
	}
	if m.tab == agentsTab {
		if m.creation != nil {
			m.backCreation()
			return
		}
		m.agentID, m.agentRow, m.connecting = "", "", false
	}
}

// Use the same read failure for the displayed rows and for invalidating
// actions that were opened before that failure arrived.
func (m *tuiModel) tabReadError() (string, error) {
	switch m.tab {
	case roomTab:
		switch {
		case m.data.roomErr != nil:
			return "room status", m.data.roomErr
		case m.data.webErr != nil:
			return "web page server status", m.data.webErr
		default:
			return "settings", m.data.configErr
		}
	case agentsTab:
		if m.data.roomErr != nil {
			return "room status", m.data.roomErr
		}
		if state := m.roomState(); state == "running" || state == "pending" {
			return m.agentReadError()
		}
	case settingsTab:
		return "settings", m.data.configErr
	case pluginsTab:
		if m.data.pluginsErr != nil {
			return "plugins", m.data.pluginsErr
		}
		if m.roomState() == "running" {
			return "plugin status", m.data.pluginStatusErr
		}
	case helpTab:
		if m.data.versionErr != nil {
			return "version", m.data.versionErr
		}
		return "room status", m.data.roomErr
	}
	return "", nil
}

type tuiReadView struct {
	tab      tuiTab
	rows     []tuiRow
	selected tuiRow
	running  bool
}

func (m *tuiModel) readView() tuiReadView {
	view := tuiReadView{tab: m.tab, rows: m.rows(), running: m.roomState() == "running"}
	if index := m.rowIndex(view.rows); index >= 0 {
		view.selected = view.rows[index]
	}
	return view
}

func (v tuiReadView) replacement() string {
	if len(v.rows) == 1 {
		switch id := v.rows[0].id; id {
		case "error", "start-room", "agents-pending", "plugins-pending", "settings-pending":
			return id
		}
	}
	return ""
}

func (v tuiReadView) keepsDialogRow(before tuiRow) bool {
	if before.id == "" {
		return true
	}
	for _, row := range v.rows {
		if row.id == before.id {
			return (row.enter != nil) == (before.enter != nil) &&
				(row.alternate != nil) == (before.alternate != nil) &&
				row.disabled == before.disabled
		}
	}
	return false
}

func (m *tuiModel) closeDialogWhenViewChanges(dialog *tuiDialog, before tuiReadView) {
	if m.dialog != dialog {
		return
	}
	after := m.readView()
	if before.tab != after.tab || before.replacement() != after.replacement() || !after.keepsDialogRow(before.selected) {
		m.closeDialog()
		return
	}
	if after.tab == helpTab {
		changed := after.selected.name != before.selected.name
		roomChanged := after.running != before.running && dialog.kind == "confirm"
		switch after.selected.id {
		case "update":
			if dialog.kind == "confirm" && (changed || roomChanged) {
				m.closeDialog()
			}
		case "channel":
			if (dialog.kind == "pick" || dialog.kind == "confirm") &&
				(after.selected.value != before.selected.value || roomChanged) {
				m.closeDialog()
			}
		}
	}
	if dialog.kind == "pick" && dialog.title == "App" && m.creation != nil {
		var highlighted string
		if len(dialog.options) != 0 {
			highlighted = dialog.options[dialog.index].value
		}
		m.chooseApp()
		if len(dialog.emptyText) != 0 && slices.Equal(dialog.emptyText, m.dialog.emptyText) {
			m.dialog.index = dialog.index
		}
		for i, option := range m.dialog.options {
			if option.value == highlighted {
				m.dialog.index = i
				break
			}
		}
	}
}

func (m *tuiModel) rows() []tuiRow {
	if what, err := m.tabReadError(); err != nil {
		return tuiReadFailure(what, err)
	}
	switch m.tab {
	case agentsTab:
		return m.agentRows()
	case settingsTab:
		return m.settingRows()
	case pluginsTab:
		return m.pluginRows()
	case helpTab:
		return m.helpRows()
	default:
		return m.roomRows()
	}
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/google/uuid"
	"github.com/mattn/go-isatty"
)

func noArgTerminal(stdin, stdout *os.File) bool {
	return stdin != nil && stdout != nil && isatty.IsTerminal(stdin.Fd()) && isatty.IsTerminal(stdout.Fd())
}

func runTUI() error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve Teamup manager executable: %w", err)
	}
	model := newTUIModel(executable)
	_, err = tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return err
}

type tuiStatus struct {
	ProjectPath, Core, Server, WebUI, Harnesses, Workers string
	Initialized                                          bool
}

func inspectTUIStatus(cwd string) tuiStatus {
	s := tuiStatus{ProjectPath: cwd, Core: "not installed", Server: "unknown", WebUI: "unknown", Harnesses: "unknown", Workers: "unknown"}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return s
	}
	s.Initialized, s.ProjectPath = true, selected.Root
	if doc, err := toolchain.Read(selected.Root); err == nil && toolchain.VerifyCore(selected.Root, corePath(selected.Root)) == nil {
		s.Core = doc.Core.Version
		if runtimeStatus, err := runtimecore.Probe(context.Background(), selected.Root); err == nil && runtimeStatus.Reachable {
			s.Server = "running"
		} else if errors.Is(err, runtimecore.ErrNotRunning) {
			s.Server = "stopped"
		}
	}
	return s
}

type tuiAction struct {
	ID, Label, Detail                 string
	Argv                              []string
	DisabledReason                    string
	Destructive, WebUI, ExitOnSuccess bool
}

func (a tuiAction) Title() string { return a.Label }
func (a tuiAction) Description() string {
	if a.DisabledReason != "" {
		return a.Detail + " — unavailable: " + a.DisabledReason
	}
	return a.Detail
}
func (a tuiAction) FilterValue() string { return a.Label }

func fixedHomeActions(status tuiStatus) []tuiAction {
	running, stopped := status.Server == "running", status.Server == "stopped"
	disabled := func(ok bool, reason string) string {
		if ok {
			return ""
		}
		return reason
	}
	return []tuiAction{
		{ID: "webui", Label: "Open the Web UI", Detail: "Open the project dashboard", Argv: []string{"webui"}, WebUI: true},
		{ID: "connect", Label: "Agents · connect a coding tool", Detail: "Connect Claude Code, Codex, OpenCode or Copilot"},
		{ID: "spawn", Label: "Agents · add a worker", Detail: "Start a managed coding worker"},
		{ID: "workers", Label: "Agents · manage workers", Detail: "Pause, resume, change model or stop a task"},
		{ID: "server-up", Label: "Server · start", Detail: "Start the project server", Argv: []string{"server", "up", "-d"}, DisabledReason: disabled(!running, "server is already running")},
		{ID: "server-down", Label: "Server · stop", Detail: "Stop the project server", Argv: []string{"server", "down"}, DisabledReason: disabled(!stopped, "server is already stopped")},
		{ID: "server-status", Label: "Server · status", Detail: "Show server status", Argv: []string{"server", "status"}},
		{ID: "plugins", Label: "Plugins and settings · turn plugins on or off", Detail: "Enable or disable a plugin"},
		{ID: "configure", Label: "Plugins and settings · configure", Detail: "Configure a plugin"},
		{ID: "diagnostics", Label: "Help and diagnostics · diagnostics", Detail: "Run project diagnostics", Argv: []string{"diagnostics"}},
		{ID: "version", Label: "Help and diagnostics · version", Detail: "Show manager and core versions", Argv: []string{"version"}},
		{ID: "help", Label: "Help and diagnostics · Show all commands", Detail: "Show the complete command index", Argv: []string{"help"}},
		{ID: "destroy", Label: "Danger zone · remove Teamup from this project", Detail: "Permanently remove project-owned Teamup state", Argv: []string{"destroy", "--yes"}, Destructive: true, ExitOnSuccess: true},
	}
}

var actionCommandSamples = map[string][]string{
	"init": {"init"}, "install": {"install", "core@latest"}, "connector": {"connector", "claude", "install"},
	"spawn": {"worker", "spawn", "--harness", "claude", "--yes"}, "pause": {"worker", "pause", "binding", "--yes"},
	"resume": {"worker", "resume", "binding", "--yes"}, "stop-task": {"worker", "stop-task", "binding", "--yes"},
	"configure-worker": {"service", "invoke", "teamup.session-manager", "worker.configure", "--input", `{"binding_id":"binding","expected_revision":1,"model":"model"}`, "--idempotency-key", "key", "--yes"},
	"server-up":        {"server", "up", "-d"}, "server-down": {"server", "down"}, "server-status": {"server", "status"},
	"plugin-enable": {"plugin", "enable", "id"}, "plugin-disable": {"plugin", "disable", "id"}, "configure": {"configure", "id"},
	"diagnostics": {"diagnostics"}, "version": {"version"}, "help": {"help"}, "destroy": {"destroy", "--yes"}, "webui": {"webui"},
}

type configureWorkerInput struct {
	BindingID        string `json:"binding_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	Model            string `json:"model"`
	ReasoningEffort  string `json:"reasoning_effort,omitempty"`
}

func configureWorkerArgv(binding string, revision int64, model, effort, key string) ([]string, error) {
	if binding == "" || revision < 1 || model == "" || key == "" {
		return nil, errors.New("binding, revision, model and idempotency key are required")
	}
	body, err := json.Marshal(configureWorkerInput{binding, revision, model, effort})
	if err != nil {
		return nil, err
	}
	return []string{"service", "invoke", "teamup.session-manager", "worker.configure", "--input", string(body), "--idempotency-key", key, "--yes"}, nil
}

func inspectAndConfigureWorkerArgv(executable, binding, model, effort string) ([]string, error) {
	// Inspect immediately before confirmation so the optimistic revision shown
	// in the command is the freshest one available to this action.
	command := exec.Command(executable, "worker", "show", binding, "--json")
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("inspect worker %s: %w", binding, err)
	}
	var document struct {
		Binding struct {
			BindingID string `json:"binding_id"`
			Revision  int64  `json:"revision"`
		} `json:"binding"`
	}
	if err := json.Unmarshal(output, &document); err != nil {
		return nil, fmt.Errorf("decode worker inspection: %w", err)
	}
	if document.Binding.BindingID != binding {
		return nil, errors.New("worker inspection returned a different binding")
	}
	return configureWorkerArgv(binding, document.Binding.Revision, model, effort, "tui-"+uuid.NewString())
}

func quoteArgv(executable string, argv []string) string {
	parts := make([]string, 0, len(argv)+1)
	parts = append(parts, quoteArg(executable))
	for _, a := range argv {
		parts = append(parts, quoteArg(a))
	}
	return strings.Join(parts, " ")
}
func quoteArg(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '_' || r == '-' || r == '.' || r == '/' || r == ':' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

type childEvent struct {
	text string
	done bool
	err  error
}
type childRun struct {
	cmd    *exec.Cmd
	events chan childEvent
	once   sync.Once
}

func startChild(executable string, argv []string) (*childRun, error) {
	cmd := exec.Command(executable, argv...)
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	stderr, e := cmd.StderrPipe()
	if e != nil {
		return nil, e
	}
	r := &childRun{cmd: cmd, events: make(chan childEvent, 64)}
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	var readers sync.WaitGroup
	readers.Add(2)
	copyStream := func(rd io.Reader) {
		defer readers.Done()
		buf := make([]byte, 4096)
		for {
			n, er := rd.Read(buf)
			if n > 0 {
				r.events <- childEvent{text: string(bytes.Clone(buf[:n]))}
			}
			if er != nil {
				return
			}
		}
	}
	go copyStream(stdout)
	go copyStream(stderr)
	go func() {
		err := cmd.Wait()
		readers.Wait()
		r.events <- childEvent{done: true, err: err}
		close(r.events)
	}()
	return r, nil
}
func (r *childRun) cancel() {
	r.once.Do(func() {
		if r != nil && r.cmd != nil && r.cmd.Process != nil {
			_ = r.cmd.Process.Signal(os.Interrupt)
			if runtime.GOOS == "windows" {
				_ = r.cmd.Process.Kill()
			}
		}
	})
}
func awaitChild(r *childRun) tea.Cmd {
	return func() tea.Msg {
		e, ok := <-r.events
		if !ok {
			return childEvent{done: true}
		}
		return e
	}
}

type tuiScreen int

const (
	screenSetup tuiScreen = iota
	screenHome
	screenConfirm
	screenTypedConfirm
	screenOutput
	screenResult
	screenForm
	screenHelp
	screenSummary
)

type setupState string

const (
	setupPending     setupState = "pending"
	setupCompleted   setupState = "completed"
	setupSkipped     setupState = "skipped"
	setupUnavailable setupState = "unavailable"
	setupFailed      setupState = "failed"
)

type setupStep struct {
	label string
	state setupState
}
type harnessChoice struct {
	id, binary          string
	available, selected bool
}

type tuiModel struct {
	executable, cwd              string
	status                       tuiStatus
	screen                       tuiScreen
	previous                     tuiScreen
	menu                         list.Model
	setup                        []setupStep
	setupIndex                   int
	action                       tuiAction
	input                        textinput.Model
	formKind                     string
	output                       viewport.Model
	runner                       *childRun
	pending                      [][]string
	result                       string
	width, height                int
	showHelp, noColor, destroyed bool
	inSetupAction                bool
	cancelRequested              bool
	harnesses                    []harnessChoice
	harnessIndex                 int
}

func newTUIModel(executable string) *tuiModel {
	cwd, _ := os.Getwd()
	s := inspectTUIStatus(cwd)
	m := &tuiModel{executable: executable, cwd: cwd, status: s, noColor: os.Getenv("NO_COLOR") != "", width: 100, height: 30}
	m.setup = []setupStep{{"Initialise this folder", setupPending}, {"Install the core", setupPending}, {"Connect coding tools", setupPending}, {"Start the server", setupPending}, {"Open the Web UI", setupPending}}
	for _, h := range []harnessChoice{{id: "claude", binary: "claude"}, {id: "codex", binary: "codex"}, {id: "opencode", binary: "opencode"}, {id: "copilot", binary: "copilot"}} {
		_, err := exec.LookPath(h.binary)
		h.available = err == nil
		h.selected = h.available
		m.harnesses = append(m.harnesses, h)
	}
	m.input = textinput.New()
	m.input.Prompt = "> "
	m.output = viewport.New(96, 16)
	if s.Initialized {
		m.openHome()
	} else {
		m.screen = screenSetup
	}
	return m
}
func (m *tuiModel) Init() tea.Cmd { return nil }
func (m *tuiModel) openHome() {
	m.status = inspectTUIStatus(m.cwd)
	items := make([]list.Item, 0)
	for _, a := range fixedHomeActions(m.status) {
		items = append(items, a)
	}
	m.menu = list.New(items, list.NewDefaultDelegate(), max(30, m.width-4), max(10, m.height-10))
	m.menu.Title = "What would you like to do?"
	m.menu.SetShowHelp(false)
	m.screen = screenHome
}
func (m *tuiModel) setAction(a tuiAction) {
	if a.DisabledReason != "" {
		m.result = a.DisabledReason
		m.screen = screenResult
		return
	}
	m.action = a
	if a.Destructive {
		m.input.SetValue("")
		m.input.Placeholder = "type yes"
		m.input.Focus()
		m.screen = screenTypedConfirm
	} else {
		m.screen = screenConfirm
	}
}
func (m *tuiModel) setupAction() tuiAction {
	switch m.setupIndex {
	case 0:
		return tuiAction{ID: "init", Label: "Initialise", Argv: []string{"init"}}
	case 1:
		return tuiAction{ID: "install", Label: "Install core", Argv: []string{"install", "core@latest"}}
	case 2:
		return tuiAction{ID: "connect", Label: "Connect coding tools"}
	case 3:
		return tuiAction{ID: "server-up", Label: "Start server", Argv: []string{"server", "up", "-d"}}
	default:
		return tuiAction{ID: "webui", Label: "Open Web UI", Argv: []string{"webui"}, WebUI: true}
	}
}
func (m *tuiModel) advanceSetup(state setupState) {
	m.setup[m.setupIndex].state = state
	m.setupIndex++
	if (m.setupIndex == 1 && state != setupCompleted) || (m.setupIndex == 2 && state != setupCompleted) {
		for m.setupIndex < len(m.setup) {
			m.setup[m.setupIndex].state = setupUnavailable
			m.setupIndex++
		}
	}
	if m.setupIndex >= len(m.setup) {
		m.screen = screenSummary
	}
}
func (m *tuiModel) beginRun() tea.Cmd {
	r, e := startChild(m.executable, m.action.Argv)
	if e != nil {
		m.result = e.Error()
		m.screen = screenResult
		return nil
	}
	m.runner = r
	m.output.SetContent(quoteArgv(m.executable, m.action.Argv) + "\n\n")
	m.screen = screenOutput
	return awaitChild(r)
}
func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = v.Width, v.Height
		m.output.Width = max(20, v.Width-4)
		m.output.Height = max(5, v.Height-10)
		if m.screen == screenHome {
			m.menu.SetSize(max(30, v.Width-4), max(10, v.Height-10))
		}
		return m, nil
	case childEvent:
		if v.text != "" {
			m.output.SetContent(m.output.View() + v.text)
			m.output.GotoBottom()
		}
		if !v.done {
			return m, awaitChild(m.runner)
		}
		ok := v.err == nil
		if m.action.WebUI && m.cancelRequested {
			m.cancelRequested = false
			m.runner = nil
			m.status = inspectTUIStatus(m.cwd)
			if m.inSetupAction {
				m.advanceSetup(setupCompleted)
				m.inSetupAction = false
			} else {
				m.openHome()
			}
			return m, nil
		}
		if ok && len(m.pending) > 0 {
			m.action.Argv, m.pending = m.pending[0], m.pending[1:]
			return m, m.beginRun()
		}
		m.result = "Completed successfully."
		if v.err != nil {
			m.result = "Failed: " + v.err.Error()
		}
		if m.inSetupAction && m.setupIndex < len(m.setup) && m.screen == screenOutput {
			m.advanceSetup(map[bool]setupState{true: setupCompleted, false: setupFailed}[ok])
			m.inSetupAction = false
		}
		if m.action.ExitOnSuccess && ok {
			m.destroyed = true
			m.result = "Teamup project destroyed."
			m.screen = screenResult
			return m, tea.Quit
		}
		m.runner = nil
		m.cancelRequested = false
		m.status = inspectTUIStatus(m.cwd)
		if m.screen == screenOutput {
			m.screen = screenResult
		}
		return m, nil
	case tea.KeyMsg:
		key := v.String()
		if key == "?" && m.screen != screenForm && m.screen != screenTypedConfirm {
			m.showHelp = !m.showHelp
			return m, nil
		}
		if m.screen == screenOutput {
			if key == "ctrl+c" || key == "esc" {
				m.cancelRequested = true
				m.runner.cancel()
			}
			var c tea.Cmd
			m.output, c = m.output.Update(msg)
			return m, c
		}
		if m.screen == screenForm || m.screen == screenTypedConfirm {
			if key == "esc" {
				m.input.Blur()
				if m.status.Initialized {
					m.openHome()
				} else {
					m.screen = screenSetup
				}
				return m, nil
			}
			if key == "enter" {
				value := strings.TrimSpace(m.input.Value())
				if m.screen == screenTypedConfirm {
					if value != "yes" {
						m.result = "Removal cancelled: type yes exactly."
						m.screen = screenResult
						return m, nil
					}
					m.screen = screenConfirm
					return m, nil
				}
				return m, m.finishForm(value)
			}
			var c tea.Cmd
			m.input, c = m.input.Update(msg)
			return m, c
		}
		if key == "q" || key == "ctrl+c" {
			return m, tea.Quit
		}
		if m.screen == screenConfirm {
			if key == "esc" || key == "backspace" {
				if m.status.Initialized {
					m.openHome()
				} else {
					m.screen = screenSetup
				}
				return m, nil
			}
			if key == "enter" || key == "y" {
				return m, m.beginRun()
			}
			return m, nil
		}
		if m.screen == screenResult {
			if key == "enter" || key == "esc" || key == "backspace" {
				if m.status.Initialized {
					m.openHome()
				} else if m.setupIndex < len(m.setup) {
					m.screen = screenSetup
				} else {
					m.screen = screenSummary
				}
			}
			return m, nil
		}
		if m.screen == screenSummary {
			if key == "enter" {
				m.status = inspectTUIStatus(m.cwd)
				if m.status.Initialized {
					m.openHome()
				} else {
					m.setupIndex = 0
					for i := range m.setup {
						m.setup[i].state = setupPending
					}
					m.screen = screenSetup
				}
			}
			return m, nil
		}
		if m.screen == screenSetup {
			if m.setupIndex == 2 {
				if key == "up" || key == "k" {
					if m.harnessIndex > 0 {
						m.harnessIndex--
					}
					return m, nil
				}
				if key == "down" || key == "j" {
					if m.harnessIndex < len(m.harnesses)-1 {
						m.harnessIndex++
					}
					return m, nil
				}
				if key == " " && m.harnesses[m.harnessIndex].available {
					m.harnesses[m.harnessIndex].selected = !m.harnesses[m.harnessIndex].selected
					return m, nil
				}
			}
			if key == "s" {
				m.advanceSetup(setupSkipped)
				return m, nil
			}
			if key == "esc" || key == "backspace" {
				m.advanceSetup(setupSkipped)
				return m, nil
			}
			if key == "enter" {
				a := m.setupAction()
				if a.ID == "connect" {
					selected := []string{}
					for _, h := range m.harnesses {
						if h.available && h.selected {
							selected = append(selected, h.id)
						}
					}
					if len(selected) == 0 {
						m.advanceSetup(setupSkipped)
						return m, nil
					}
					a = tuiAction{ID: "connector", Label: "Connect coding tools", Argv: []string{"connector", selected[0], "install"}}
					// Further selected connectors are run as explicit child argv after the first.
					for _, id := range selected[1:] {
						m.pending = append(m.pending, []string{"connector", id, "install"})
					}
				}
				m.inSetupAction = true
				m.setAction(a)
			}
			return m, nil
		}
		if m.screen == screenHome {
			var c tea.Cmd
			m.menu, c = m.menu.Update(msg)
			if key == "enter" {
				if a, ok := m.menu.SelectedItem().(tuiAction); ok {
					m.chooseHome(a)
				}
			}
			return m, c
		}
	case tea.MouseMsg:
		if m.screen == screenHome {
			var c tea.Cmd
			m.menu, c = m.menu.Update(msg)
			return m, c
		}
	}
	return m, nil
}
func (m *tuiModel) startForm(kind, prompt, value string) {
	m.formKind = kind
	m.input.SetValue(value)
	m.input.Placeholder = prompt
	m.input.Focus()
	m.previous = m.screen
	m.screen = screenForm
}
func (m *tuiModel) finishForm(value string) tea.Cmd {
	if value == "" {
		m.result = "A value is required."
		m.screen = screenResult
		return nil
	}
	switch m.formKind {
	case "connector":
		m.setAction(tuiAction{ID: "connector", Label: "Connect " + value, Argv: []string{"connector", value, "install"}})
	case "spawn":
		m.setAction(tuiAction{ID: "spawn", Label: "Add worker", Argv: []string{"worker", "spawn", "--harness", value, "--yes"}})
	case "binding":
		p := strings.Fields(value)
		if len(p) >= 3 && p[0] == "model" {
			effort := ""
			if len(p) == 4 {
				effort = p[3]
			}
			if len(p) > 4 {
				m.result = "Enter: model binding-id model [reasoning-effort]"
				m.screen = screenResult
				return nil
			}
			argv, err := inspectAndConfigureWorkerArgv(m.executable, p[1], p[2], effort)
			if err != nil {
				m.result = err.Error()
				m.screen = screenResult
				return nil
			}
			m.setAction(tuiAction{ID: "configure-worker", Label: "Change worker model", Argv: argv})
			break
		}
		if len(p) != 2 {
			m.result = "Enter an action and binding, for example: pause binding-id or model binding-id model"
			m.screen = screenResult
			return nil
		}
		verb := p[0]
		if verb != "pause" && verb != "resume" && verb != "stop-task" {
			m.result = "Action must be pause, resume, or stop-task."
			m.screen = screenResult
			return nil
		}
		m.setAction(tuiAction{ID: verb, Label: "Worker " + verb, Argv: []string{"worker", verb, p[1], "--yes"}})
	case "plugin":
		p := strings.Fields(value)
		if len(p) != 2 || (p[0] != "enable" && p[0] != "disable") {
			m.result = "Enter enable or disable followed by a plugin ID."
			m.screen = screenResult
			return nil
		}
		m.setAction(tuiAction{ID: "plugin-" + p[0], Label: "Plugin " + p[0], Argv: []string{"plugin", p[0], p[1]}})
	case "configure":
		m.setAction(tuiAction{ID: "configure", Label: "Configure plugin", Argv: []string{"configure", value}})
	}
	return nil
}
func (m *tuiModel) chooseHome(a tuiAction) {
	switch a.ID {
	case "connect":
		m.startForm("connector", "Coding tool", "claude")
	case "spawn":
		m.startForm("spawn", "Harness", "claude")
	case "workers":
		m.startForm("binding", "action binding-id", "")
	case "plugins":
		m.startForm("plugin", "enable|disable plugin-id", "")
	case "configure":
		m.startForm("configure", "plugin-id", "")
	default:
		m.setAction(a)
	}
}
func (m *tuiModel) View() string {
	var b strings.Builder
	b.WriteString("Teamup\n\n")
	fmt.Fprintf(&b, "Project: %s (%s)\nCore: %s · Server: %s · Web UI: %s\nHarnesses: %s · Workers: %s\n\n", m.status.ProjectPath, map[bool]string{true: "initialised", false: "not initialised"}[m.status.Initialized], m.status.Core, m.status.Server, m.status.WebUI, m.status.Harnesses, m.status.Workers)
	if m.showHelp {
		b.WriteString("Keys: ↑/↓ or j/k move · Enter choose/confirm · Esc/Backspace back · q quit · ? help · Ctrl+C cancel action\n\n")
	}
	switch m.screen {
	case screenSetup:
		fmt.Fprintf(&b, "Setup guide — step %d of %d\n%s\n\nEnter: continue · s: skip\n", m.setupIndex+1, len(m.setup), m.setup[m.setupIndex].label)
		if m.setupIndex == 2 {
			b.WriteString("Space toggles detected tools:\n")
			for i, h := range m.harnesses {
				cursor := " "
				if i == m.harnessIndex {
					cursor = ">"
				}
				mark := "[ ]"
				reason := ""
				if h.selected {
					mark = "[x]"
				}
				if !h.available {
					mark = "[-]"
					reason = " — not found on this machine"
				}
				fmt.Fprintf(&b, "%s %s %s%s\n", cursor, mark, h.id, reason)
			}
		}
	case screenHome:
		b.WriteString(m.menu.View())
	case screenConfirm:
		b.WriteString("Confirm command\n\n" + quoteArgv(m.executable, m.action.Argv) + "\n\nEnter or y: run · Esc: back\n")
	case screenTypedConfirm:
		b.WriteString("This removes Teamup from this project. Type yes to continue.\n\n" + m.input.View())
	case screenForm:
		b.WriteString(m.input.Placeholder + "\n\n" + m.input.View())
	case screenOutput:
		b.WriteString("Running — Ctrl+C cancels")
		if m.action.WebUI {
			b.WriteString(" · Esc: Stop and return")
		}
		b.WriteString("\n\n" + m.output.View())
	case screenResult:
		b.WriteString(m.result + "\n\nEnter: return\n")
	case screenSummary:
		b.WriteString("Setup summary\n")
		for _, s := range m.setup {
			fmt.Fprintf(&b, "  %-24s %s\n", s.label, s.state)
		}
		b.WriteString("\nEnter: continue\n")
	}
	b.WriteString("\n↑/↓ or j/k · Enter choose · Esc back · q quit · ? keys\n")
	return b.String()
}

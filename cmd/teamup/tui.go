package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
	_ "github.com/4piu/agent-teamup/internal/tuibackground" // settles the background before bubbletea loads
	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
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
	if model.status.RootRefusal != nil {
		return model.status.RootRefusal
	}
	final, err := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	if finished, ok := final.(*tuiModel); ok && finished.destroyed {
		_, _ = fmt.Fprintln(os.Stdout, "Teamup project destroyed.")
	}
	return err
}

type tuiStatus struct {
	RootRefusal                                          error
	ProjectPath, Core, Server, WebUI, Harnesses, Workers string
	Initialized                                          bool
}

func inspectTUIStatus(cwd string, executable ...string) tuiStatus {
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
		} else if localruntime.IsRootRefusal(err) {
			s.RootRefusal = err
			return s
		} else if errors.Is(err, runtimecore.ErrNotRunning) {
			s.Server = "stopped"
		}
		if len(executable) > 0 {
			if output, err := queryJSON(executable[0], selected.Root, "worker", "list", "--json"); err == nil {
				var page struct {
					Members []struct {
						Kind       string `json:"kind"`
						Membership string `json:"membership"`
					} `json:"members"`
				}
				if json.Unmarshal(output, &page) == nil {
					count := 0
					for _, member := range page.Members {
						if member.Kind == "agent" && member.Membership != "dismissed" {
							count++
						}
					}
					s.Workers = strconv.Itoa(count)
				}
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(selected.Root, ".teamup", "data", "plugins", "teamup.webui", "listen.json")); err == nil {
		var listen struct {
			Port int `json:"port"`
		}
		if json.Unmarshal(data, &listen) == nil && listen.Port > 0 {
			s.WebUI = fmt.Sprintf("http://127.0.0.1:%d/", listen.Port)
		}
	}
	connected := []string{}
	for _, probe := range []struct{ id, path, needle string }{{"claude", filepath.Join(selected.Root, ".mcp.json"), "teamup"}, {"opencode", filepath.Join(selected.Root, ".opencode", "plugins", "teamup.js"), ""}, {"codex", filepath.Join(selected.Root, ".codex", "config.toml"), "teamup"}, {"copilot", filepath.Join(selected.Root, ".github", "extensions", "teamup", "extension.mjs"), "teamup"}} {
		if data, err := os.ReadFile(probe.path); err == nil && (probe.needle == "" || bytes.Contains(data, []byte(probe.needle))) {
			connected = append(connected, probe.id)
		}
	}
	if len(connected) > 0 {
		s.Harnesses = strings.Join(connected, ", ")
	} else {
		s.Harnesses = "none"
	}
	return s
}

func queryJSON(executable, dir string, argv ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, argv...)
	cmd.Dir = dir
	return cmd.Output()
}

type tuiAction struct {
	ID, Label, Detail                 string
	Argv                              []string
	DisabledReason                    string
	Destructive, WebUI, ExitOnSuccess bool
	Managed, HostOffline, MailPaused  bool
	RemoveOptions                     []string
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
		{ID: "workers", Label: "Agents · manage workers", Detail: "Manage agents and room delivery"},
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
	"pause":  {"worker", "pause", "mem_worker"},
	"resume": {"worker", "resume", "mem_worker"}, "stop-task": {"worker", "stop-task", "mem_worker"},
	"configure-worker": {"worker", "model", "mem_worker", "--model", "model"},
	"server-up":        {"server", "up", "-d"}, "server-down": {"server", "down"}, "server-status": {"server", "status"},
	"plugin-enable": {"plugin", "enable", "id"}, "plugin-disable": {"plugin", "disable", "id"}, "configure": {"configure", "id"},
	"diagnostics": {"diagnostics"}, "version": {"version"}, "help": {"help"}, "destroy": {"destroy", "--yes"}, "webui": {"webui"},
}

func configureWorkerArgv(member, model, effort string) ([]string, error) {
	if member == "" || model == "" {
		return nil, errors.New("member and model are required")
	}
	argv := []string{"worker", "model", member, "--model", model}
	if effort != "" {
		argv = append(argv, "--effort", effort)
	}
	return argv, nil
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
type childEventWriter struct{ events chan<- childEvent }

func (w childEventWriter) Write(p []byte) (int, error) {
	w.events <- childEvent{text: string(append([]byte(nil), p...))}
	return len(p), nil
}

func startChild(executable string, argv []string) (*childRun, error) {
	cmd := exec.Command(executable, argv...)
	cmd.WaitDelay = 2 * time.Second
	r := &childRun{cmd: cmd, events: make(chan childEvent, 64)}
	cmd.Stdout, cmd.Stderr = childEventWriter{r.events}, childEventWriter{r.events}
	if e := cmd.Start(); e != nil {
		return nil, e
	}
	go func() {
		// exec.Cmd owns the copy goroutines for non-file writers. Wait drains them
		// before it returns, while WaitDelay bounds descendants retaining pipes.
		err := cmd.Wait()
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
	screenSelect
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
	formBinding                  string
	selectPurpose                string
	output                       viewport.Model
	runner                       *childRun
	pending                      [][]string
	followups                    []tuiAction
	result                       string
	width, height                int
	showHelp, noColor, destroyed bool
	inSetupAction                bool
	cancelRequested              bool
	harnesses                    []harnessChoice
	harnessIndex                 int
}

func (m *tuiModel) openSelect(purpose, title string, actions []tuiAction) {
	items := make([]list.Item, len(actions))
	for i := range actions {
		items[i] = actions[i]
	}
	m.menu = list.New(items, list.NewDefaultDelegate(), max(30, m.width-4), max(8, m.height-10))
	m.menu.Title = title
	m.menu.SetShowHelp(false)
	m.selectPurpose = purpose
	m.screen = screenSelect
}

func (m *tuiModel) harnessActions(command string) []tuiAction {
	out := []tuiAction{}
	for _, h := range m.harnesses {
		reason := ""
		if !h.available {
			reason = "not found on this machine"
		}
		argv := []string{"connector", h.id, "install"}
		out = append(out, tuiAction{ID: command + ":" + h.id, Label: h.id, Detail: "Coding tool", Argv: argv, DisabledReason: reason})
	}
	return out
}

func (m *tuiModel) workerActions() []tuiAction {
	output, err := queryJSON(m.executable, m.cwd, "worker", "list", "--json")
	if err != nil {
		return []tuiAction{{Label: "Workers unavailable", DisabledReason: err.Error()}}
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
			} `json:"worker"`
		} `json:"members"`
	}
	if json.Unmarshal(output, &page) != nil {
		return []tuiAction{{Label: "Workers unavailable", DisabledReason: "invalid worker list"}}
	}
	output, err = queryJSON(m.executable, m.cwd, "worker", "hosts", "--json")
	if err != nil {
		return []tuiAction{{Label: "Workers unavailable", DisabledReason: err.Error()}}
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
		return []tuiAction{{Label: "Workers unavailable", DisabledReason: "invalid host list"}}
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
		options := []string{"keep"}
		if w := member.Worker; w != nil {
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
				return []tuiAction{{Label: "Workers unavailable", DisabledReason: err.Error()}}
			}
			var history struct {
				Items []struct {
					Kind  string `json:"kind"`
					State string `json:"state"`
				} `json:"items"`
			}
			if json.Unmarshal(output, &history) != nil {
				return []tuiAction{{Label: "Workers unavailable", DisabledReason: "invalid worker history"}}
			}
			if len(history.Items) > 0 && history.Items[0].State == "pending" && (history.Items[0].Kind == "create" || history.Items[0].Kind == "add_existing") {
				badge = "Creating…"
			}
		}
		if member.Worker != nil {
			if cell := cli.RuntimeLimitsCell(member.Worker.Limits, time.Now()); cell != "" {
				badge += " · " + cell
			}
		}
		if member.MailPaused {
			badge += " · mail paused"
		}
		out = append(out, tuiAction{ID: "worker-member:" + member.ID, Label: member.DisplayName, Detail: badge, Managed: member.ControlMode == "managed", HostOffline: offline, MailPaused: member.MailPaused, RemoveOptions: options})
	}
	if len(out) == 0 {
		out = append(out, tuiAction{Label: "Add workers from the web page, or with teamup worker create.", DisabledReason: "add an agent first"})
	}
	return out
}

func workerPanelActions(member string, selected tuiAction) []tuiAction {
	pause := "pause"
	label := "Pause room delivery"
	if selected.MailPaused {
		pause = "resume"
		label = "Resume room delivery"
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
	output, err := queryJSON(m.executable, m.cwd, "plugin", "list", "--json")
	if err != nil {
		return []tuiAction{{Label: "Plugins unavailable", DisabledReason: err.Error()}}
	}
	var page struct {
		Plugins []struct {
			PluginID string `json:"plugin_id"`
		} `json:"plugins"`
	}
	if json.Unmarshal(output, &page) != nil {
		return []tuiAction{{Label: "Plugins unavailable", DisabledReason: "invalid plugin catalog"}}
	}
	out := []tuiAction{}
	for _, p := range page.Plugins {
		out = append(out, tuiAction{ID: "plugin-id:" + p.PluginID, Label: p.PluginID, Detail: "Installed plugin"})
	}
	if len(out) == 0 {
		out = append(out, tuiAction{Label: "No installed plugins", DisabledReason: "install a plugin first"})
	}
	return out
}

func (m *tuiModel) chooseSelected(a tuiAction) {
	if a.DisabledReason != "" {
		m.result = a.DisabledReason
		m.screen = screenResult
		return
	}
	switch m.selectPurpose {
	case "worker":
		member := strings.TrimPrefix(a.ID, "worker-member:")
		m.formBinding = member
		m.openSelect("worker-action", "Manage "+a.Label, workerPanelActions(member, a))
	case "worker-action":
		if a.ID == "model" {
			m.startForm("worker-model", "model [reasoning-effort]", "")
		} else if a.ID == "remove" {
			options := []tuiAction{}
			for _, option := range a.RemoveOptions {
				options = append(options, tuiAction{ID: "remove-" + option, Label: map[string]string{"keep": "Keep conversation", "archive": "Archive conversation", "delete": "Delete conversation"}[option], Argv: []string{"worker", "remove", m.formBinding, "--conversation", option, "--yes"}})
			}
			m.openSelect("worker-remove", "Remove worker", options)
		} else {
			m.setAction(a)
		}
	case "worker-remove":
		m.setAction(a)
	case "plugin":
		id := strings.TrimPrefix(a.ID, "plugin-id:")
		m.openSelect("plugin-action", "Manage "+id, []tuiAction{{ID: "plugin-enable", Label: "Turn on", Argv: []string{"plugin", "enable", id}}, {ID: "plugin-disable", Label: "Turn off", Argv: append([]string{"plugin", "disable", id}, func() []string {
			if id == "teamup.session-manager" {
				return []string{"--yes"}
			}
			return nil
		}()...)}, {ID: "configure", Label: "Configure", Argv: []string{"configure", id}}})
		m.formBinding = id
	case "plugin-action":
		if a.ID == "plugin-disable" && m.formBinding == "teamup.session-manager" {
			a.Destructive = true
		}
		m.setAction(a)
	case "configure":
		id := strings.TrimPrefix(a.ID, "plugin-id:")
		m.setAction(tuiAction{ID: "configure", Label: "Configure " + id, Argv: []string{"configure", id}})
	case "core-source":
		if a.ID == "custom-source" {
			m.startForm("install-source", "Local path, HTTPS URL, or release selector", "")
		} else {
			m.inSetupAction = true
			m.setAction(a)
		}
	default:
		m.setAction(a)
	}
}

func newTUIModel(executable string) *tuiModel {
	cwd, _ := os.Getwd()
	s := inspectTUIStatus(cwd, executable)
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
	m.status = inspectTUIStatus(m.cwd, m.executable)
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
	m.pending = nil
	m.followups = nil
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
			m.status = inspectTUIStatus(m.cwd, m.executable)
			if m.inSetupAction {
				m.advanceSetup(setupCompleted)
				m.inSetupAction = false
			} else {
				m.openHome()
			}
			return m, nil
		}
		if m.cancelRequested {
			m.followups, m.pending = nil, nil
		}
		if ok && len(m.followups) > 0 {
			m.action, m.followups = m.followups[0], m.followups[1:]
			m.runner = nil
			m.screen = screenConfirm
			return m, nil
		}
		if !ok {
			m.followups, m.pending = nil, nil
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
		m.status = inspectTUIStatus(m.cwd, m.executable)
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
						m.result = "Action cancelled: type yes exactly."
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
				m.followups, m.pending = nil, nil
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
				m.status = inspectTUIStatus(m.cwd, m.executable)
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
				m.followups, m.pending = nil, nil
				if m.setupIndex == 0 {
					return m, tea.Quit
				}
				m.setupIndex--
				return m, nil
			}
			if key == "enter" {
				a := m.setupAction()
				if m.setupIndex == 1 {
					m.openSelect("core-source", "Choose core source", []tuiAction{{ID: "install", Label: "Latest stable core (default)", Argv: []string{"install", "core@latest"}}, {ID: "custom-source", Label: "Another source", Detail: "Local path, HTTPS URL, or release selector"}})
					return m, nil
				}
				var followups []tuiAction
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
						followups = append(followups, tuiAction{ID: "connector", Label: "Connect " + id, Argv: []string{"connector", id, "install"}})
					}
				}
				m.inSetupAction = true
				m.setAction(a)
				m.followups = followups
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
		if m.screen == screenSelect {
			if key == "esc" || key == "backspace" {
				if m.status.Initialized {
					m.openHome()
				} else {
					m.screen = screenSetup
				}
				return m, nil
			}
			var c tea.Cmd
			m.menu, c = m.menu.Update(msg)
			if key == "enter" {
				if a, ok := m.menu.SelectedItem().(tuiAction); ok {
					m.chooseSelected(a)
				}
			}
			return m, c
		}
	case tea.MouseMsg:
		if m.screen == screenSetup && m.setupIndex == 2 {
			event := tea.MouseEvent(v)
			if event.Button == tea.MouseButtonLeft && event.Action == tea.MouseActionPress {
				index := event.Y - 9
				if index >= 0 && index < len(m.harnesses) && m.harnesses[index].available {
					m.harnessIndex = index
					m.harnesses[index].selected = !m.harnesses[index].selected
				}
				return m, nil
			}
		}
		if m.screen == screenHome || m.screen == screenSelect {
			event := tea.MouseEvent(v)
			if event.Button == tea.MouseButtonLeft && event.Action == tea.MouseActionPress {
				index := (event.Y - 8) / 2
				if index >= 0 && index < len(m.menu.Items()) {
					m.menu.Select(index)
				}
				if a, ok := m.menu.SelectedItem().(tuiAction); ok {
					if m.screen == screenHome {
						m.chooseHome(a)
					} else {
						m.chooseSelected(a)
					}
				}
				return m, nil
			}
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
	case "install-source":
		m.inSetupAction = true
		m.setAction(tuiAction{ID: "install", Label: "Install core", Argv: []string{"install", value}})
	case "worker-model":
		p := strings.Fields(value)
		if len(p) < 1 || len(p) > 2 {
			m.result = "Enter a model and optional reasoning effort."
			m.screen = screenResult
			return nil
		}
		effort := ""
		if len(p) == 2 {
			effort = p[1]
		}
		argv, err := configureWorkerArgv(m.formBinding, p[0], effort)
		if err != nil {
			m.result = err.Error()
			m.screen = screenResult
			return nil
		}
		m.setAction(tuiAction{ID: "configure-worker", Label: "Change worker model", Argv: argv})
	}
	return nil
}
func (m *tuiModel) chooseHome(a tuiAction) {
	switch a.ID {
	case "connect":
		m.openSelect("connect", "Connect a coding tool", m.harnessActions("connector"))
	case "workers":
		m.openSelect("worker", "Choose a worker", m.workerActions())
	case "plugins":
		m.openSelect("plugin", "Choose a plugin", m.pluginActions())
	case "configure":
		m.openSelect("configure", "Choose a plugin", m.pluginActions())
	default:
		m.setAction(a)
	}
}
func (m *tuiModel) View() string {
	if m.status.RootRefusal != nil {
		return m.status.RootRefusal.Error() + "\n"
	}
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
	case screenHome, screenSelect:
		if m.screen == screenHome {
			b.WriteString("Add workers from the web page, or with teamup worker create.\n\n")
		}
		b.WriteString(m.menu.View())
	case screenConfirm:
		b.WriteString("Confirm command\n\n" + quoteArgv(m.executable, m.action.Argv) + "\n\nEnter or y: run · Esc: back\n")
	case screenTypedConfirm:
		if m.action.ID == "plugin-disable" {
			b.WriteString("Turning off the session manager stops its owned controllers. Type yes to continue.\n\n" + m.input.View())
		} else {
			b.WriteString("This removes Teamup from this project. Type yes to continue.\n\n" + m.input.View())
		}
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

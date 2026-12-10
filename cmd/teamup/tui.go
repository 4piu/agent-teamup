package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
	_ "github.com/4piu/agent-teamup/internal/tuibackground" // settles the background before bubbletea loads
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
	if !model.status.setUp() {
		input := bufio.NewReader(os.Stdin)
		question := fmt.Sprintf("Set up Teamup in %s and start it? [y/N]", model.status.ProjectPath)
		if !askSetupQuestion(input, os.Stdout, question, false) {
			fmt.Fprintln(os.Stdout, "Nothing changed. Run teamup here when you want to set it up.")
			return nil
		}
		if err := runSetupWithInput(nil, input, true); err != nil {
			return err
		}
		model = newTUIModel(executable)
	}
	final, err := tea.NewProgram(model, tea.WithAltScreen()).Run()
	if finished, ok := final.(*tuiModel); ok {
		if finished.status.RootRefusal != nil {
			return finished.status.RootRefusal
		}
		if finished.destroyed {
			_, _ = fmt.Fprintln(os.Stdout, "Teamup project destroyed.")
		}
	}
	return err
}

type tuiStatus struct {
	RootRefusal                error
	ProjectPath, Server, WebUI string
	Initialized, CoreInstalled bool
}

func (s tuiStatus) setUp() bool { return s.Initialized && s.CoreInstalled }

func inspectTUIStatus(cwd string) tuiStatus {
	s := tuiStatus{ProjectPath: cwd, Server: "unknown", WebUI: "unknown"}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	selected, err := project.Discover(ctx, cwd)
	if err != nil {
		return s
	}
	s.Initialized, s.ProjectPath = true, selected.Root
	s.CoreInstalled = toolchain.VerifyCore(selected.Root, corePath(selected.Root)) == nil
	if s.CoreInstalled {
		_, state, err := runtimecore.InspectPassive(ctx, selected.Root)
		switch {
		case localruntime.IsRootRefusal(err):
			s.RootRefusal = err
			return s
		case state == runtimecore.PassiveServerRunning:
			s.Server = "running"
		case state == runtimecore.PassiveServerAbsent:
			s.Server = "stopped"
		default:
			if status, err := runtimecore.GetStatus(ctx, selected.Root); err == nil {
				if status.State == "starting" || status.State == "stopping" {
					s.Server = status.State
				}
			}

		}
	}
	if address := cli.SavedRoomAddress(selected.Root); address != "" {
		s.WebUI = address
	}
	return s
}

func queryJSON(executable, dir string, argv ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, argv...)
	cmd.Dir = dir
	output, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		detail := strings.TrimSpace(string(exit.Stderr))
		if detail == "" {
			detail = strings.TrimSpace(string(output))
		}
		if detail != "" {
			return nil, errors.New(detail)
		}
	}
	return output, err
}

type tuiAction struct {
	ID, Label, Detail, DisabledReason                 string
	Argv                                              []string
	Destructive, WebUI, ExitOnSuccess, ReadOnly       bool
	Managed, HostOffline, MailPaused, Online, Enabled bool
	RemoveOptions                                     []string
	State, Model                                      string
}

func homeActions(status tuiStatus) []tuiAction {
	open := tuiAction{ID: "webui", Label: "Open the room in your browser", Argv: []string{"open"}, WebUI: true}
	room := tuiAction{ID: "server-up", Label: "Start the room", Argv: []string{"start"}}
	switch status.Server {
	case "running":
		room = tuiAction{ID: "server-down", Label: "Stop the room", Argv: []string{"stop"}}
	case "stopped":
		open.DisabledReason = "Start the room first"
	case "starting", "stopping":
		open.DisabledReason = "Wait for the room"
		room.DisabledReason = open.DisabledReason
	}
	return []tuiAction{open, {ID: "add", Label: "Add an agent"}, room}
}

var actionCommandSamples = map[string][]string{
	"connector": {"connector", "claude", "install"},
	"pause":     {"agent", "pause", "mem_worker"},
	"resume":    {"agent", "resume", "mem_worker"}, "stop-task": {"agent", "stop-task", "mem_worker"},
	"configure-worker": {"agent", "model", "mem_worker", "--model", "model"},
	"server-up":        {"start"}, "server-down": {"stop"}, "server-status": {"status"},
	"plugin-enable": {"plugin", "enable", "id"}, "plugin-disable": {"plugin", "disable", "id"}, "configure": {"plugin", "configure", "id"},
	"diagnostics": {"check"}, "version": {"version"}, "help": {"help"}, "destroy": {"delete", "--yes"}, "webui": {"open"},
}

func configureWorkerArgv(member, model, effort string) ([]string, error) {
	if member == "" || model == "" {
		return nil, errors.New("member and model are required")
	}
	argv := []string{"agent", "model", member, "--model", model}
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

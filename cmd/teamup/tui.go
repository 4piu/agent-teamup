package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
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
		question := fmt.Sprintf("Set up Teamup in %s? [y/N]", model.status.ProjectPath)
		if !askSetupQuestion(input, os.Stdout, question, false) {
			fmt.Fprintln(os.Stdout, "Nothing changed. Run teamup here when you want to set it up.")
			return nil
		}
		roomReady, err := runSetupWithInput(nil, input, true)
		if err != nil || !roomReady {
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
			_, _ = fmt.Fprintln(os.Stdout, "Teamup was removed from this folder.")
		}
	}
	return err
}

type tuiStatus struct {
	RootRefusal                error
	ProjectPath, Server        string
	Initialized, CoreInstalled bool
}

func (s tuiStatus) setUp() bool { return s.Initialized && s.CoreInstalled }

func inspectTUIStatus(cwd string) tuiStatus {
	s := tuiStatus{ProjectPath: cwd, Server: "unknown"}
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
	return s
}

func queryJSON(executable, dir string, argv ...string) ([]byte, error) {
	timeout := 2 * time.Second
	if len(argv) > 0 && argv[0] == "status" {
		timeout += updateCheckTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, argv...)
	cmd.Dir, cmd.WaitDelay = dir, time.Second
	if len(argv) > 0 && argv[0] == "agent" {
		cmd.Env = append(cmd.Environ(), cli.AgentMenuPassiveRead+"=1")
	}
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

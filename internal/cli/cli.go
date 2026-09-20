// Package cli implements the dependency-free teamup command dispatcher.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// Stable process exit codes.
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
)

const testCommandsEnvironment = "TEAMUP_ENABLE_TEST_COMMANDS"

// Environment returns the value of an environment variable.
type Environment func(string) string

// Run dispatches one CLI invocation and returns a stable process exit code.
// Command output is written to stdout; diagnostics and usage errors go to stderr.
func Run(args []string, getenv Environment, stdout, stderr io.Writer) int {
	return RunWithIO(args, getenv, os.Stdin, stdout, stderr)
}

// RunWithIO is the testable command entry point, including standard input for
// commands such as `chat send --text-file -`.
func RunWithIO(args []string, getenv Environment, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		writeUsage(stderr)
		return ExitUsage
	}

	switch args[0] {
	case "help", "--help", "-h":
		if len(args) != 1 {
			return usageError(stderr, "help accepts no arguments")
		}
		writeUsage(stdout)
		return ExitOK
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "server":
		return runServer(args[1:], stdout, stderr)
	case "chat":
		return runChat(args[1:], getenv, stdin, stdout, stderr)
	case "connector":
		return runConnector(args[1:], stdin, stdout, stderr)
	case "__server-child":
		if len(args) != 1 {
			return usageError(stderr, "invalid internal server command")
		}
		if err := runtimecore.RunServerChild(); err != nil {
			_, _ = fmt.Fprintf(stderr, "teamup: server child: %v\n", err)
			return ExitFailure
		}
		return ExitOK
	case "__test":
		if getenv == nil || getenv(testCommandsEnvironment) != "1" {
			return usageError(stderr, "unknown command %q", args[0])
		}
		return runTestCommand(args[1:], stdout, stderr)
	default:
		return usageError(stderr, "unknown command %q", args[0])
	}
}

func runConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "codex" || args[1] != "mcp" {
		return usageError(stderr, "usage: teamup connector codex mcp")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := codex.RunMCP(ctx, stdin, stdout); err != nil && !errors.Is(err, context.Canceled) {
		return commandError(stderr, "run Codex connector", err)
	}
	return ExitOK
}

func runInit(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		return usageError(stderr, "usage: teamup init [path]")
	}
	path := ""
	if len(args) == 1 {
		path = args[0]
	}
	initialized, err := runtimecore.Init(context.Background(), path)
	if err != nil {
		return commandError(stderr, "initialize project", err)
	}
	_, _ = fmt.Fprintf(stdout, "Initialized project %s at %s\n", initialized.Binding.ProjectID, initialized.Root)
	return ExitOK
}

func runServer(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return usageError(stderr, "usage: teamup server status|ensure|up|down|on-demand")
	}
	ctx := context.Background()
	switch args[0] {
	case "status":
		jsonOutput := len(args) == 2 && args[1] == "--json"
		if len(args) > 2 || len(args) == 2 && !jsonOutput {
			return usageError(stderr, "usage: teamup server status [--json]")
		}
		status, err := runtimecore.GetStatus(ctx, "")
		if err != nil {
			return commandError(stderr, "server status", err)
		}
		if !writeServerStatus(stdout, stderr, status, jsonOutput) {
			return ExitFailure
		}
		return ExitOK
	case "ensure":
		jsonOutput := len(args) == 2 && args[1] == "--json"
		if len(args) > 2 || len(args) == 2 && !jsonOutput {
			return usageError(stderr, "usage: teamup server ensure [--json]")
		}
		status, err := runtimecore.Ensure(ctx, "")
		if err != nil {
			return commandError(stderr, "ensure server", err)
		}
		if !writeServerStatus(stdout, stderr, status, jsonOutput) {
			return ExitFailure
		}
		return ExitOK
	case "up":
		detached := len(args) == 2 && args[1] == "-d"
		if len(args) > 2 || (len(args) == 2 && !detached) {
			return usageError(stderr, "usage: teamup server up [-d]")
		}
		if !detached {
			_, _ = io.WriteString(stdout, "Starting project server in the foreground...\n")
		}
		status, err := runtimecore.Up(ctx, "", !detached)
		if err != nil {
			return commandError(stderr, "start server", err)
		}
		writeServerStatus(stdout, stderr, status, false)
		return ExitOK
	case "down":
		force := len(args) == 2 && args[1] == "--force"
		if len(args) > 2 || (len(args) == 2 && !force) {
			return usageError(stderr, "usage: teamup server down [--force]")
		}
		status, err := runtimecore.Down(ctx, "", force)
		if err != nil {
			return commandError(stderr, "stop server", err)
		}
		writeServerStatus(stdout, stderr, status, false)
		return ExitOK
	case "on-demand":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return usageError(stderr, "usage: teamup server on-demand on|off")
		}
		status, err := runtimecore.SetOnDemand(ctx, "", args[1] == "on")
		if err != nil {
			return commandError(stderr, "set on-demand preference", err)
		}
		_, _ = fmt.Fprintf(stdout, "On-demand activation: %s (project %s)\n", args[1], status.ProjectID)
		return ExitOK
	default:
		return usageError(stderr, "unknown server command %q", args[0])
	}
}

func writeServerStatus(writer, stderr io.Writer, status runtimecore.Status, jsonOutput bool) bool {
	if jsonOutput {
		encoder := json.NewEncoder(writer)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(status); err != nil {
			_, _ = fmt.Fprintf(stderr, "teamup: write server status: %v\n", err)
			return false
		}
		return true
	}
	_, _ = fmt.Fprintf(writer, "Project: %s\nState: %s\nOn-demand: %t\n", status.ProjectID, status.State, status.OnDemand)
	if status.PID != 0 {
		_, _ = fmt.Fprintf(writer, "PID: %d\nSocket: %s\nManual hold: %t\n", status.PID, status.SocketPath, status.ManualHold)
	}
	return true
}

func commandError(stderr io.Writer, operation string, err error) int {
	if errors.Is(err, runtimecore.ErrOnDemandDisabled) {
		_, _ = fmt.Fprintf(stderr, "teamup: %s: %v\n", operation, err)
		return ExitFailure
	}
	_, _ = fmt.Fprintf(stderr, "teamup: %s: %v\n", operation, err)
	return ExitFailure
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	info := buildinfo.Current()

	switch {
	case len(args) == 0:
		_, _ = fmt.Fprintf(stdout, "%s %s\n", info.Name, info.Version)
		return ExitOK
	case len(args) == 1 && args[0] == "--json":
		encoder := json.NewEncoder(stdout)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(info); err != nil {
			_, _ = fmt.Fprintf(stderr, "teamup: write version output: %v\n", err)
			return ExitFailure
		}
		return ExitOK
	default:
		return usageError(stderr, "usage: teamup version [--json]")
	}
}

func runTestCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 2 && args[0] == "echo" {
		_, _ = fmt.Fprintln(stdout, args[1])
		return ExitOK
	}
	if len(args) == 2 && args[0] == "presence" && (args[1] == "on" || args[1] == "off") {
		if err := runtimecore.SetFixturePresence(context.Background(), "", args[1] == "on"); err != nil {
			return commandError(stderr, "set fixture presence", err)
		}
		_, _ = fmt.Fprintf(stdout, "Fixture presence: %s\n", args[1])
		return ExitOK
	}
	return usageError(stderr, "invalid test command")
}

func usageError(stderr io.Writer, format string, args ...any) int {
	_, _ = fmt.Fprintf(stderr, "teamup: "+format+"\n", args...)
	return ExitUsage
}

func writeUsage(w io.Writer) {
	_, _ = io.WriteString(w, `Usage:
  teamup init [path]
  teamup server status [--json]
  teamup server ensure [--json]
  teamup server up [-d]
  teamup server down [--force]
  teamup server on-demand on|off
  teamup chat members|channels|snapshot|history|inbox|show|acknowledge|send|deliveries|delivery|redeliver|watch
  teamup connector codex mcp
  teamup version [--json]
  teamup help
`)
}

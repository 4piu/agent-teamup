package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

type operatorCommand struct {
	args  []string
	start *roomStartingCommand
}

// prepareOperatorCommand applies a pending install before the selected core
// handles the command. A command that explicitly starts the room
// is run by the selected core with its readiness output held until application.
func prepareOperatorCommand(core string, args []string, stdin io.Reader, stdout, stderr io.Writer) (operatorCommand, error) {
	command := operatorCommand{args: args}
	access := cli.OperatorRoomAccess(args, stdin)
	if access == cli.NoRoomAccess {
		return command, nil
	}
	selected, err := currentProject()
	if err != nil {
		return command, err
	}
	pending, err := toolchain.PendingTurnOns(selected.Root)
	if err != nil {
		return command, installTurnOnError{&toolchain.PendingTurnOnFileError{Err: err}}
	}
	if len(pending) == 0 {
		return command, nil
	}

	if access == cli.ConfirmRoomUse {
		if code := cli.ConfirmAgentManagerDisable(args[2:], stdin, stdout, stderr, slices.Contains(args[2:], "--json")); code != cli.ExitOK {
			return command, childExit(code)
		}
		// The pinned core receives the recorded consent and owns the disable.
		command.args = append(slices.Clone(args), "--yes")
		access = cli.UseRoom
	}

	ctx := context.Background()
	status, state, _ := runtimecore.InspectPassive(ctx, selected.Root)
	if state != runtimecore.PassiveServerRunning {
		switch access {
		case cli.StartRoom:
			command.start = &roomStartingCommand{core: core, args: command.args, root: selected.Root, stdin: stdin}
			return command, nil
		case cli.UseRoom:
			if args[0] == "open" && !webUISelected(selected.Root) {
				return command, nil
			}
			status, err = runtimecore.Ensure(runtimecore.WithLauncherCore(ctx, core), selected.Root)
		case cli.WaitForRoom:
			status, err = waitForOperatorRoom(selected.Root)
		default:
			return command, nil
		}
		if errors.Is(err, runtimecore.ErrOnDemandDisabled) {
			// Let the selected command write its own stopped-room diagnostic.
			return command, nil
		}
		if err != nil {
			return command, installTurnOnError{err}
		}
	}
	if err := cli.ApplyPendingTurnOns(ctx, selected.Root, status.SocketPath, nil); err != nil {
		return command, installTurnOnError{err}
	}
	return command, nil
}

func webUISelected(root string) bool {
	doc, err := toolchain.Read(root)
	if err != nil {
		return false
	}
	_, selected := doc.Plugins["teamup.webui"]
	return selected
}

func waitForOperatorRoom(root string) (runtimecore.Status, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(os.Stderr, cli.RoomWatchWaitNotice)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := runtimecore.Probe(ctx, root)
		if err == nil {
			return status, nil
		}
		if !errors.Is(err, runtimecore.ErrNotRunning) {
			return runtimecore.Status{}, err
		}
		select {
		case <-ctx.Done():
			return runtimecore.Status{}, childExit(0)
		case <-ticker.C:
		}
	}
}

type roomStartingCommand struct {
	core  string
	args  []string
	root  string
	stdin io.Reader
}

func (start *roomStartingCommand) run(stdout, stderr io.Writer) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writer := &roomStartOutput{ctx: ctx, root: start.root, cancel: cancel, output: stdout}
	command := exec.CommandContext(ctx, start.core, start.args...)
	command.Stdin, command.Stdout, command.Stderr = start.stdin, writer, stderr
	err := runCoreCommand(command)
	if writer.failure != nil {
		return installTurnOnError{writer.failure}
	}
	if err == nil && !writer.applied {
		status, state, _ := runtimecore.InspectPassive(ctx, start.root)
		if state == runtimecore.PassiveServerRunning {
			if err := cli.ApplyPendingTurnOns(ctx, start.root, status.SocketPath, nil); err != nil {
				return installTurnOnError{err}
			}
		}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return childExit(exit.ExitCode())
	}
	return err
}

// The core writes startup progress before it starts and its success output
// after the room is ready. Verify the room independently before writing any
// success output. The core still owns the foreground process and shutdown.
type roomStartOutput struct {
	ctx     context.Context
	root    string
	cancel  context.CancelFunc
	output  io.Writer
	applied bool
	failure error
}

func (output *roomStartOutput) Write(data []byte) (int, error) {
	if !output.applied {
		status, state, _ := runtimecore.InspectPassive(output.ctx, output.root)
		if state == runtimecore.PassiveServerRunning {
			if err := cli.ApplyPendingTurnOns(output.ctx, output.root, status.SocketPath, nil); err != nil {
				output.failure = err
				output.cancel()
				return 0, err
			}
			output.applied = true
		}
	}
	return output.output.Write(data)
}

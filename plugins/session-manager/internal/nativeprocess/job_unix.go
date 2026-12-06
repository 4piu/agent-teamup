//go:build linux || darwin

package nativeprocess

import (
	"context"
	"os/exec"
	"syscall"
)

const TerminateEndsGroup = false

type commandState struct{ groupProbe bool }

func (command *Command) Terminate() error {
	return syscall.Kill(-command.PID(), syscall.SIGTERM)
}

func (command *Command) Kill() error {
	return syscall.Kill(-command.PID(), syscall.SIGKILL)
}

// NewGroupProbe retains the SDK probes' original group and context handling.
func NewGroupProbe(ctx context.Context, path string, args ...string) *Command {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	return &Command{Cmd: cmd, commandState: commandState{groupProbe: true}}
}

func (command *Command) startGroupProbe() error {
	if err := command.Cmd.Start(); err != nil {
		return err
	}
	command.appPID = command.Process.Pid
	return nil
}

//go:build linux || darwin

package nativeprocess

import (
	"os/exec"
)

// Command exposes the native app PID even when another process reaps it.
type Command struct {
	*exec.Cmd
	appPID int
}

func NewCommand(path string, args ...string) *Command {
	return &Command{Cmd: exec.Command(path, args...)}
}

func (command *Command) PID() int {
	if command == nil {
		return 0
	}
	return command.appPID
}

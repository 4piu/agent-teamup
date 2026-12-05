//go:build linux || darwin

package nativeprocess

import (
	"os"
	"os/exec"
)

// Command exposes the native app PID even when another process reaps it.
type Command struct {
	*exec.Cmd
	appPID int
	parent *os.File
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

func (command *Command) Wait() error {
	err := command.Cmd.Wait()
	if command.parent != nil {
		_ = command.parent.Close()
	}
	return err
}

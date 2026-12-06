//go:build !windows

package parentexit

import "os/exec"

func StartOwned(command *exec.Cmd, _ *Pipe, _ bool, start func(*exec.Cmd) error) error {
	return start(command)
}

func WaitOwned(command *exec.Cmd) error { return command.Wait() }

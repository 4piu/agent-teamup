//go:build linux

package main

import (
	"os/exec"
	"syscall"
)

func configureOwnedMCP(command *exec.Cmd) (*parentExitPipe, error) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return nil, nil
}

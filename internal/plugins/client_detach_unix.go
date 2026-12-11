//go:build !windows

package plugins

import (
	"os/exec"
	"syscall"
)

func startDetachedClient(command *exec.Cmd) (bool, error) {
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return false, command.Start()
}

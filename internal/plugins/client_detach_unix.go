//go:build !windows

package plugins

import (
	"os/exec"
	"syscall"
)

func configureDetachedClient(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

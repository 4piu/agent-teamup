//go:build !windows

package plugins

import (
	"os/exec"
	"syscall"
)

func configureDetachedClient(command *exec.Cmd) (jobBound bool, err error) {
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return false, nil
}

//go:build !linux && !windows

package claude

import (
	"os/exec"
	"syscall"
)

// isolateStatusLineCommand runs the inner command in its own process group,
// killed when the wrapper's context ends.
func isolateStatusLineCommand(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
}

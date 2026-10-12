package claude

import (
	"os/exec"
	"syscall"
)

// isolateStatusLineCommand runs the inner command in its own process group,
// killed when the wrapper's context ends (a catchable signal). If the
// wrapper dies abruptly, the parent-death signal kills the immediate child
// only, not its descendants.
func isolateStatusLineCommand(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
}

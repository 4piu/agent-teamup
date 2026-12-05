package runtime

import (
	"os/exec"
	"syscall"

	"github.com/4piu/agent-teamup/internal/parentexit"
	"golang.org/x/sys/unix"
)

func configureServerChildCommand(command *exec.Cmd, workingDirectory string, foreground bool) {
	command.Dir = workingDirectory
	if !foreground {
		command.Env = parentexit.WithoutMarker(command)
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
}

func childExited(pid int) bool {
	// SZOMB is the Darwin kernel's zombie state (sys/proc.h).
	const zombie = 5
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err != nil || info.Proc.P_stat == zombie
}

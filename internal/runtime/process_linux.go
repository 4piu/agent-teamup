package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func configureServerChildCommand(command *exec.Cmd, workingDirectory string, foreground bool) {
	command.Dir = workingDirectory
	if foreground {
		command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
		return
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// childExited reports whether the started child has already exited (it stays
// a zombie, with its start identity, until it is waited for).
func childExited(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	end := strings.LastIndexByte(string(data), ')')
	return end < 0 || end+2 >= len(data) || data[end+2] == 'Z' || data[end+2] == 'X'
}

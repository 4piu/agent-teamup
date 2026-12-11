package plugins

import (
	"os/exec"

	"golang.org/x/sys/windows"
)

func configureDetachedClient(command *exec.Cmd) {
	command.SysProcAttr.CreationFlags |= windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB
}

package plugins

import (
	"os/exec"

	"github.com/4piu/agent-teamup/internal/parentexit"
)

func configureOwnedProcess(*exec.Cmd) {}

func signalOwnedProcess(command *exec.Cmd) error { return parentexit.SignalOwned(command) }

func terminateOwnedProcess(command *exec.Cmd) error { return parentexit.TerminateOwned(command) }

package plugins

import (
	"os/exec"

	"github.com/4piu/agent-teamup/internal/parentexit"
)

func startDetachedClient(command *exec.Cmd) (bool, error) {
	return parentexit.StartDetached(command)
}

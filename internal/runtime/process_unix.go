//go:build linux || darwin

package runtime

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
)

func startServerCommand(command *exec.Cmd, _ *parentexit.Pipe, _ bool, _ string) (bool, error) {
	return false, command.Start()
}
func isUnboundEndpoint(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}
func signalIdentifiedProcess(descriptor localruntime.Descriptor, signal syscall.Signal) error {
	if !processMatches(descriptor) {
		return errors.New("refusing to signal process with mismatched start identity")
	}
	return syscall.Kill(descriptor.PID, signal)
}

func openServerLogFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
}

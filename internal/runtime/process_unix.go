//go:build linux || darwin

package runtime

import (
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"os"
	"os/exec"
	"syscall"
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

func checkExecutableDirectory(bin string) error {
	info, err := os.Lstat(bin)
	if err != nil {
		return fmt.Errorf("inspect project executable directory: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0o700 {
		return errors.New("unsafe project executable directory")
	}
	return nil
}

func openServerLogFile(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
}

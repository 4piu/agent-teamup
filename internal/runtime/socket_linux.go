package runtime

import (
	"net"
	"syscall"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func listenProjectSocket(_ string, path string) (*net.UnixListener, error) {
	oldUmask := syscall.Umask(0o077)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(oldUmask)
	return listener, err
}

func cleanupSocket(path string) error {
	return validateSocket(path)
}

func validateSocket(path string) error {
	return localruntime.ValidateSocketPath(path)
}

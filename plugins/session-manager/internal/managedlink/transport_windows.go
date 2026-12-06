package managedlink

import (
	"net"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func SocketPath(_, roomPipe string) (string, error) {
	return localruntime.ManagedLinkPipeName(roomPipe)
}

func validLinkPath(path string) bool { return localruntime.ValidateManagedLinkPipeName(path) == nil }

func listenSocket(path string) (net.Listener, error) { return localruntime.ListenUserPipe(path) }

// ListenUserPipe checks the client's account before returning it from Accept.
func validateLinkPeer(net.Conn) error { return nil }

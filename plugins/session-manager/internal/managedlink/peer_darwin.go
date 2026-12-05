package managedlink

import (
	"net"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func validatePeerUID(connection *net.UnixConn) error {
	return localruntime.VerifyAcceptedPeer(connection)
}

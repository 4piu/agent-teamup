package claude

import (
	"net"

	"github.com/4piu/agent-teamup/internal/connectors/internal/unixpeer"
)

func unixPeerCredentials(connection *net.UnixConn) (socketPeer, error) {
	uid, pid, err := unixpeer.Credentials(connection, true)
	return socketPeer{uid: uid, pid: pid}, err
}

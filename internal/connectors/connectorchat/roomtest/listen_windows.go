package roomtest

import (
	"net"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func listenEndpoint(projectID, address string) (net.Listener, error) {
	return localruntime.ListenPipe(projectID, address)
}

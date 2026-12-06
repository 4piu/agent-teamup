package plugininstall

import (
	"github.com/4piu/agent-teamup/internal/localruntime"
	"net"
)

func listenTestEndpoint(projectID, endpoint string) (net.Listener, error) {
	return localruntime.ListenPipe(projectID, endpoint)
}

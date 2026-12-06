//go:build !windows

package plugininstall

import "net"

func listenTestEndpoint(_, endpoint string) (net.Listener, error) {
	return net.Listen("unix", endpoint)
}

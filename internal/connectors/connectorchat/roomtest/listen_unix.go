//go:build !windows

package roomtest

import "net"

func listenEndpoint(_, address string) (net.Listener, error) { return net.Listen("unix", address) }

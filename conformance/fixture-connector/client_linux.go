package main

import (
	"context"
	"fmt"
	"net"
	"os"
)

func validDiscoverySocket(discovery runtimeDiscovery) bool {
	return discovery.SocketPath == fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), discovery.ProjectID)
}

func dialRoomSocket(ctx context.Context, path string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}

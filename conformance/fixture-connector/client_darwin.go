package main

import (
	"context"
	"net"
	"os"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func validDiscoverySocket(discovery runtimeDiscovery) bool {
	return localruntime.ValidateEndpoint(discovery.ProjectID, os.Geteuid(), discovery.SocketPath) == nil
}

func dialRoomSocket(ctx context.Context, path string) (net.Conn, error) {
	return localruntime.DialVerified(ctx, path)
}

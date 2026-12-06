package runtime

import (
	"context"
	"net"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func listenProjectSocket(projectID, path string) (net.Listener, error) {
	return localruntime.ListenPipe(projectID, path)
}

func verifiedProjectListener(listener net.Listener) net.Listener { return listener }

func cleanupSocket(path string) error { return validateSocket(path) }

func validateSocket(path string) error { return localruntime.ValidateSocketPath(path) }

// A dead process leaves no pipe to remove. The first-instance bind is the
// authoritative check that a replacement room can start.
func reconcileUnpublishedSocket(_ context.Context, resolved resolvedProject) error {
	return validateSocket(resolved.paths.SocketPath)
}

func reconcileStaleSocket(_ context.Context, resolved resolvedProject) error {
	return validateSocket(resolved.paths.SocketPath)
}

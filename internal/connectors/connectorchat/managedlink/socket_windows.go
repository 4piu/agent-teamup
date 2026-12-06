package managedlink

import (
	"context"
	"errors"
	"net"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func validDriverPath(path string) bool { return localruntime.ValidateManagedLinkPipeName(path) == nil }

func dialDriver(ctx context.Context, path string) (net.Conn, error) {
	if err := localruntime.ValidateManagedLinkPipeName(path); err != nil {
		return nil, err
	}
	conn, _, err := localruntime.DialUserPipe(ctx, path)
	var peer *localruntime.PipePeerError
	if errors.As(err, &peer) {
		return nil, errors.New("Managed link peer uid mismatch")
	}
	return conn, err
}

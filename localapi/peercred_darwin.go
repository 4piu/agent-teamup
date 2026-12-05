package localapi

import (
	"context"
	"net"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func dialVerifiedCore(ctx context.Context, socketPath string) (net.Conn, error) {
	return localruntime.DialVerified(ctx, socketPath)
}

//go:build !windows

package antigravity

import (
	"context"
	"net"
)

func dialHook(ctx context.Context, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", address)
}

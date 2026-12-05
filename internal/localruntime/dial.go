//go:build linux || darwin

package localruntime

import (
	"context"
	"errors"
	"net"
)

// DialVerified opens a Teamup endpoint and authenticates the server
// before any caller can write application data to the connection.
func DialVerified(ctx context.Context, address string) (net.Conn, error) {
	if err := ValidateSocketPath(address); err != nil {
		return nil, err
	}
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", address)
	if err != nil {
		return nil, err
	}
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		connection.Close()
		return nil, errors.New("local runtime: dialed endpoint is not a Unix connection")
	}
	if err := VerifyDialedPeer(unixConnection); err != nil {
		connection.Close()
		return nil, err
	}
	return unixConnection, nil
}

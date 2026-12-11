//go:build !windows

package managedlink

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
)

func validateDriverSocket(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("driver socket path is not canonical")
	}
	socket, err := os.Stat(path)
	if err != nil {
		return err
	}
	if socket.Mode()&os.ModeSocket == 0 {
		return errors.New("driver endpoint is not a Unix socket")
	}
	return nil
}

func validDriverPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path
}

func dialDriver(ctx context.Context, path string) (net.Conn, error) {
	if err := validateDriverSocket(path); err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := validateDriverPeerUID(conn.(*net.UnixConn)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

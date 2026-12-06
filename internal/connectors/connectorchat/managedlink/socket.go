//go:build !windows

package managedlink

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

func validateDriverSocket(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("driver socket path is not canonical")
	}
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("driver directory is not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("driver directory has the wrong owner")
	}
	socket, err := os.Lstat(path)
	if err != nil || socket.Mode()&os.ModeSocket == 0 || socket.Mode()&os.ModeSymlink != 0 || socket.Mode().Perm()&0o077 != 0 {
		return errors.New("driver endpoint is not a private Unix socket")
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

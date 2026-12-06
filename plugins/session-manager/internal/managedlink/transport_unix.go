//go:build !windows

package managedlink

import (
	"net"
	"path/filepath"
)

func validLinkPath(path string) bool { return filepath.IsAbs(path) }

func listenSocket(path string) (net.Listener, error) { return listenUnixSocket(path) }

func validateLinkPeer(conn net.Conn) error { return validatePeerUID(conn.(*net.UnixConn)) }

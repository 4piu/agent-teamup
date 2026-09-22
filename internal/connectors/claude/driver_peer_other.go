//go:build !linux

package claude

import (
	"errors"
	"net"
)

func validateDriverPeerUID(*net.UnixConn) error {
	return errors.New("Claude driver peer validation is unsupported on this platform")
}

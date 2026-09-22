//go:build !linux

package claudedriver

import (
	"errors"
	"net"
)

func validatePeerUID(*net.UnixConn) error {
	return errors.New("Claude driver peer validation is unsupported on this platform")
}

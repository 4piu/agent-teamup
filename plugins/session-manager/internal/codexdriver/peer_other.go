//go:build !linux

package codexdriver

import (
	"errors"
	"net"
)

func validatePeerUID(*net.UnixConn) error {
	return errors.New("Codex driver peer validation is unsupported on this platform")
}

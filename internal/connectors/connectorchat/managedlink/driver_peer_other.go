//go:build !linux && !darwin && !windows

package managedlink

import (
	"errors"
	"net"
)

func validateDriverPeerUID(*net.UnixConn) error {
	return errors.New("Managed link peer validation is unsupported on this platform")
}

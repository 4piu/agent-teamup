//go:build linux

package managedlink

import (
	"errors"
	"net"
	"os"
	"syscall"
)

func validateDriverPeerUID(connection *net.UnixConn) error {
	raw, err := connection.SyscallConn()
	if err != nil {
		return errors.New("inspect Managed link peer")
	}
	var credentials *syscall.Ucred
	var socketError error
	if err = raw.Control(func(descriptor uintptr) {
		credentials, socketError = syscall.GetsockoptUcred(int(descriptor), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || socketError != nil || credentials == nil {
		return errors.New("inspect Managed link peer credentials")
	}
	if credentials.Uid != uint32(os.Getuid()) {
		return errors.New("Managed link peer uid mismatch")
	}
	return nil
}

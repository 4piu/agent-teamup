//go:build linux

package codexdriver

import (
	"errors"
	"net"
	"os"
	"syscall"
)

func validatePeerUID(connection *net.UnixConn) error {
	raw, err := connection.SyscallConn()
	if err != nil {
		return errors.New("inspect Codex driver peer")
	}
	var credentials *syscall.Ucred
	var socketError error
	if err = raw.Control(func(descriptor uintptr) {
		credentials, socketError = syscall.GetsockoptUcred(int(descriptor), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || socketError != nil || credentials == nil {
		return errors.New("inspect Codex driver peer credentials")
	}
	if credentials.Uid != uint32(os.Getuid()) {
		return errors.New("Codex driver peer uid mismatch")
	}
	return nil
}

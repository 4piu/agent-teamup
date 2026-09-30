//go:build linux

package service

import (
	"net"
	"os"
	"syscall"
)

func deletePeerIsOwner(connection net.Conn) bool {
	unix, ok := connection.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := unix.SyscallConn()
	if err != nil {
		return false
	}
	allowed := false
	if err := raw.Control(func(fd uintptr) {
		credential, readErr := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		allowed = readErr == nil && credential.Uid == uint32(os.Geteuid())
	}); err != nil {
		return false
	}
	return allowed
}

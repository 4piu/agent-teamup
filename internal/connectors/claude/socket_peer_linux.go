package claude

import (
	"net"
	"syscall"
)

func unixPeerCredentials(connection *net.UnixConn) (socketPeer, error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return socketPeer{}, err
	}
	var credentials *syscall.Ucred
	var controlErr error
	if err = raw.Control(func(fd uintptr) {
		credentials, controlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return socketPeer{}, err
	}
	if controlErr != nil {
		return socketPeer{}, controlErr
	}
	return socketPeer{uid: credentials.Uid, pid: int(credentials.Pid)}, nil
}

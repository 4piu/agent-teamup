//go:build linux

package antigravity

import (
	"net"
	"syscall"
)

// listenHook listens on the conversation's abstract Unix socket and accepts
// only a peer with the connector's own uid (SO_PEERCRED).
func listenHook(address, conversation string, euid int, port *port) (*hookListener, error) {
	listener, err := net.Listen("unix", address)
	if err != nil {
		return nil, err
	}
	l := &hookListener{listener: listener}
	l.serve(conversation, euid, port, peerUID)
	return l, nil
}

func peerUID(connection net.Conn) (uint32, bool) {
	unix, ok := connection.(*net.UnixConn)
	if !ok {
		return 0, false
	}
	raw, err := unix.SyscallConn()
	if err != nil {
		return 0, false
	}
	var credentials *syscall.Ucred
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credentials, controlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || controlErr != nil || credentials == nil {
		return 0, false
	}
	return credentials.Uid, true
}

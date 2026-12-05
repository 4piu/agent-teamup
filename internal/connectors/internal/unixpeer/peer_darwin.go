package unixpeer

import (
	"net"

	"golang.org/x/sys/unix"
)

// Credentials reads the peer UID and, when requested, the PID from a connected socket.
func Credentials(connection *net.UnixConn, withPID bool) (uid uint32, pid int, err error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		credentials, readErr := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if readErr != nil {
			socketErr = readErr
			return
		}
		uid = credentials.Uid
		if withPID {
			pid, socketErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		}
	}); err != nil {
		return 0, 0, err
	}
	return uid, pid, socketErr
}

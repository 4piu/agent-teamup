package managedlink

import (
	"errors"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func validatePeerUID(connection *net.UnixConn) error {
	raw, err := connection.SyscallConn()
	if err != nil {
		return errors.New("inspect Claude driver peer")
	}
	var credentials *unix.Xucred
	var socketError error
	if err = raw.Control(func(descriptor uintptr) {
		credentials, socketError = unix.GetsockoptXucred(int(descriptor), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil || socketError != nil || credentials == nil {
		return errors.New("inspect Claude driver peer credentials")
	}
	if credentials.Uid != uint32(os.Geteuid()) {
		return errors.New("Claude driver peer uid mismatch")
	}
	return nil
}

package localruntime

import (
	"errors"
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// VerifyAcceptedPeer authenticates a Unix client before reading its data.
func VerifyAcceptedPeer(connection *net.UnixConn) error {
	return verifyUnixPeer(connection, uint32(os.Geteuid()), peerUID)
}

// VerifyDialedPeer authenticates a Unix server before sending it data.
func VerifyDialedPeer(connection *net.UnixConn) error {
	return VerifyAcceptedPeer(connection)
}

func verifyUnixPeer(connection *net.UnixConn, expected uint32, readUID func(*net.UnixConn) (uint32, error)) error {
	if connection == nil {
		return errors.New("local runtime: nil Unix connection")
	}
	uid, err := readUID(connection)
	if err != nil {
		return fmt.Errorf("local runtime: inspect peer credentials: %w", err)
	}
	if uid != expected {
		return fmt.Errorf("local runtime: peer UID %d does not match effective UID %d", uid, expected)
	}
	return nil
}

func peerUID(connection *net.UnixConn) (uint32, error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return 0, err
	}
	var credential *unix.Xucred
	var readErr error
	if err := raw.Control(func(fd uintptr) {
		credential, readErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if readErr != nil {
		return 0, readErr
	}
	return credential.Uid, nil
}

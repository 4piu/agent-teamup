//go:build linux

package localruntime

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
)

// VerifyAcceptedPeer rejects a Unix connection not owned by this effective UID.
func VerifyAcceptedPeer(connection *net.UnixConn) error {
	if connection == nil {
		return errors.New("local runtime: nil accepted Unix connection")
	}
	raw, err := connection.SyscallConn()
	if err != nil {
		return fmt.Errorf("local runtime: access accepted connection: %w", err)
	}
	var credential *syscall.Ucred
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credential, controlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return fmt.Errorf("local runtime: inspect peer credentials: %w", err)
	}
	if controlErr != nil {
		return fmt.Errorf("local runtime: inspect peer credentials: %w", controlErr)
	}
	if credential == nil {
		return errors.New("local runtime: missing peer credentials")
	}
	return verifyPeerUID(credential.Uid, uint32(os.Geteuid()))
}

func verifyPeerUID(peer, expected uint32) error {
	if peer != expected {
		return fmt.Errorf("local runtime: peer UID %d does not match effective UID %d", peer, expected)
	}
	return nil
}

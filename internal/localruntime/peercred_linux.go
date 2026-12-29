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
	return verifyUnixPeer(connection, uint32(os.Geteuid()), peerCredentials)
}

// VerifyDialedPeer rejects a dialed Unix peer not owned by this effective UID.
// It must be called before writing application data to the connection.
func VerifyDialedPeer(connection *net.UnixConn) error {
	return verifyUnixPeer(connection, uint32(os.Geteuid()), peerCredentials)
}

type peerCredentialReader func(*net.UnixConn) (*syscall.Ucred, error)

func verifyUnixPeer(connection *net.UnixConn, expected uint32, readCredentials peerCredentialReader) error {
	if connection == nil {
		return errors.New("local runtime: nil Unix connection")
	}
	if readCredentials == nil {
		return errors.New("local runtime: missing peer credential reader")
	}
	credential, err := readCredentials(connection)
	if err != nil {
		return fmt.Errorf("local runtime: inspect peer credentials: %w", err)
	}
	if credential == nil {
		return errors.New("local runtime: missing peer credentials")
	}
	return verifyPeerUID(credential.Uid, expected)
}

func peerCredentials(connection *net.UnixConn) (*syscall.Ucred, error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("access Unix connection: %w", err)
	}
	var credential *syscall.Ucred
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credential, controlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if controlErr != nil {
		return nil, controlErr
	}
	return credential, nil
}

func verifyPeerUID(peer, expected uint32) error {
	if peer != expected {
		return fmt.Errorf("local runtime: peer UID %d does not match effective UID %d", peer, expected)
	}
	return nil
}

func AcceptedPeerProcess(connection net.Conn) ProcessIdentity {
	unix, ok := connection.(*net.UnixConn)
	if !ok {
		return ProcessIdentity{}
	}
	credential, err := peerCredentials(unix)
	if err != nil {
		return ProcessIdentity{}
	}
	identity, err := IdentifyProcess(int(credential.Pid))
	if err != nil {
		return ProcessIdentity{}
	}
	return identity
}

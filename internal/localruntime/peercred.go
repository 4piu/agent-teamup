//go:build linux

package localruntime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
)

// DialVerified opens a Teamup abstract endpoint and authenticates the server
// before any caller can write application data to the connection.
func DialVerified(ctx context.Context, address string) (net.Conn, error) {
	if err := ValidateSocketPath(address); err != nil {
		return nil, err
	}
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", address)
	if err != nil {
		return nil, err
	}
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		connection.Close()
		return nil, errors.New("local runtime: dialed endpoint is not a Unix connection")
	}
	if err := VerifyDialedPeer(unixConnection); err != nil {
		connection.Close()
		return nil, err
	}
	return unixConnection, nil
}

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

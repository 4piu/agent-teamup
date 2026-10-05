//go:build linux

package localapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
)

type corePeerCredentials func(*net.UnixConn) (*syscall.Ucred, error)

// dialVerifiedCore authenticates the socket peer before HTTP can write to it.
func dialVerifiedCore(ctx context.Context, socketPath string) (net.Conn, error) {
	return dialCoreWithPeerCredentials(ctx, socketPath, readCorePeerCredentials)
}

func dialCoreWithPeerCredentials(ctx context.Context, socketPath string, read corePeerCredentials) (net.Conn, error) {
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, err
	}
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		_ = connection.Close()
		return nil, errors.New("Teamup core connection is not a Unix connection")
	}
	if err := verifyCorePeer(unixConnection, uint32(os.Geteuid()), read); err != nil {
		_ = unixConnection.Close()
		return nil, err
	}
	return unixConnection, nil
}

func verifyCorePeer(connection *net.UnixConn, expectedUID uint32, read corePeerCredentials) error {
	if connection == nil || read == nil {
		return errors.New("Teamup core peer credentials are unavailable")
	}
	credentials, err := read(connection)
	if err != nil {
		return fmt.Errorf("inspect Teamup core peer credentials: %w", err)
	}
	if credentials == nil {
		return errors.New("Teamup core peer credentials are unavailable")
	}
	if credentials.Uid != expectedUID {
		return fmt.Errorf("Teamup core peer UID %d does not match effective UID %d", credentials.Uid, expectedUID)
	}
	return nil
}

func readCorePeerCredentials(connection *net.UnixConn) (*syscall.Ucred, error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return nil, err
	}
	var credentials *syscall.Ucred
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credentials, controlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if controlErr != nil {
		return nil, controlErr
	}
	return credentials, nil
}

package webui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// dialVerifiedCore authenticates the socket peer before HTTP can write to it.
func dialVerifiedCore(ctx context.Context, socketPath string) (net.Conn, error) {
	return dialCoreWithPeerUID(ctx, socketPath, readCorePeerUID)
}

func dialCoreWithPeerUID(ctx context.Context, socketPath string, readUID func(*net.UnixConn) (uint32, error)) (net.Conn, error) {
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, err
	}
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		_ = connection.Close()
		return nil, errors.New("Teamup core connection is not a Unix connection")
	}
	uid, err := readUID(unixConnection)
	if err != nil {
		_ = connection.Close()
		return nil, fmt.Errorf("inspect Teamup core peer credentials: %w", err)
	}
	expectedUID := uint32(os.Geteuid())
	if uid != expectedUID {
		_ = connection.Close()
		return nil, fmt.Errorf("Teamup core peer UID %d does not match effective UID %d", uid, expectedUID)
	}
	return unixConnection, nil
}

func readCorePeerUID(connection *net.UnixConn) (uint32, error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return 0, err
	}
	var credentials *unix.Xucred
	var readErr error
	if err := raw.Control(func(fd uintptr) {
		credentials, readErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if readErr != nil {
		return 0, readErr
	}
	return credentials.Uid, nil
}

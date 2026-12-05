package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

// The launcher holds the lifecycle lock until the child has bound this socket
// and published readiness. Go removes the socket when the listener closes.
func listenProjectSocket(projectID, path string) (*net.UnixListener, error) {
	if err := localruntime.ValidateEndpoint(projectID, os.Geteuid(), path); err != nil {
		return nil, err
	}
	oldUmask := syscall.Umask(0o077)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(oldUmask)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

// The lifecycle lock serializes Teamup launchers and cleanups. Check the file
// type and the connection independently before removing a stale socket.
func validateSocket(path string) error {
	if err := localruntime.ValidateSocketPath(path); err != nil {
		return err
	}
	_, err := socketFile(path)
	return err
}

func socketFile(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return nil, fmt.Errorf("local runtime: %s exists and is not Teamup's socket", path)
	}
	return info, nil
}

func cleanupSocket(path string) error {
	if err := localruntime.ValidateSocketPath(path); err != nil {
		return err
	}
	info, err := socketFile(path)
	if err != nil || info == nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	conn, err := localruntime.DialVerified(ctx, path)
	if err == nil {
		conn.Close()
		return fmt.Errorf("local runtime: %s still has a listening socket", path)
	}
	if !connectionRefused(err) {
		return fmt.Errorf("check stale socket %s: %w", path, err)
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("local runtime: %s changed during stale socket cleanup", path)
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

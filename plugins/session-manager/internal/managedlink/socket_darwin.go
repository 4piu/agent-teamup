package managedlink

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const maxSocketPath = 103

// SocketPath uses the same private user temp directory as the validated
// bootstrap endpoint. The workspace itself can be longer than a socket path.
func SocketPath(workspace, roomSocket string) (string, error) {
	if !filepath.IsAbs(roomSocket) {
		return "", errors.New("managed link requires an absolute room socket")
	}
	workspace, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(workspace))
	path := filepath.Join(filepath.Dir(roomSocket), fmt.Sprintf("teamup-link-%x.sock", hash[:8]))
	if len(path) > maxSocketPath {
		return "", errors.New("managed link socket path exceeds 103 bytes")
	}
	return path, nil
}

func listenUnixSocket(path string) (*net.UnixListener, error) {
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}
	mask := syscall.Umask(0o077)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(mask)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("managed link path is not a socket")
	}
	conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return errors.New("managed link is already running")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("check stale managed link socket: %w", err)
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return errors.New("managed link socket changed during stale socket cleanup")
	}
	if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

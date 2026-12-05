package antigravity

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/internal/unixpeer"
)

var hookBindMu sync.Mutex

func listenHook(address, conversation string, euid int, port *port) (*hookListener, error) {
	listener, err := bindHook(address)
	if err != nil {
		return nil, err
	}
	l := &hookListener{listener: listener}
	l.serve(conversation, euid, port, peerUID)
	return l, nil
}

func bindHook(address string) (*net.UnixListener, error) {
	hookBindMu.Lock()
	defer hookBindMu.Unlock()
	if err := removeStaleHookSocket(address); err != nil {
		return nil, err
	}
	oldMask := syscall.Umask(0o077)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	syscall.Umask(oldMask)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(address, 0o600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func removeStaleHookSocket(address string) error {
	info, err := os.Lstat(address)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode()&os.ModeSocket == 0 || !ok || stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("local runtime: %s exists and is not Teamup's socket", address)
	}
	conn, err := net.DialTimeout("unix", address, 200*time.Millisecond)
	if err == nil {
		conn.Close()
		return fmt.Errorf("local runtime: %s still has a listening socket", address)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("check stale socket %s: %w", address, err)
	}
	current, err := os.Lstat(address)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("local runtime: %s changed during stale socket cleanup", address)
	}
	return os.Remove(address)
}

func peerUID(connection net.Conn) (uint32, bool) {
	unix, ok := connection.(*net.UnixConn)
	if !ok {
		return 0, false
	}
	uid, _, err := unixpeer.Credentials(unix, false)
	return uid, err == nil
}

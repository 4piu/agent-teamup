//go:build linux || darwin

package codex

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
)

const maximumUnixSocketPath = 103

type websocketTransport struct {
	connection *websocket.Conn
	writer     *contextWriteConn
}

func connectUnixController(ctx context.Context, socketPath, expectedVersion string, handshakeTimeout, closeGrace time.Duration) (*Controller, error) {
	transport, err := dialUnixWebSocket(ctx, socketPath, handshakeTimeout)
	if err != nil {
		return nil, err
	}
	controller, err := connectTransportController(ctx, transport, expectedVersion, closeGrace)
	if err != nil {
		return nil, err
	}
	return controller, nil
}

// dialUnixWebSocket connects to one manager-owned App Server listener. The
// endpoint is accepted only inside a same-user private directory; no TCP or
// proxy fallback is possible.
func dialUnixWebSocket(ctx context.Context, socketPath string, handshakeTimeout time.Duration) (messageTransport, error) {
	if err := validatePrivateUnixSocket(socketPath); err != nil {
		return nil, err
	}
	if handshakeTimeout <= 0 || handshakeTimeout > 30*time.Second {
		return nil, errors.New("WebSocket handshake timeout must be between zero and 30 seconds")
	}
	dialer := websocket.Dialer{
		HandshakeTimeout:  handshakeTimeout,
		Proxy:             nil,
		EnableCompression: false,
		NetDialContext: func(dialContext context.Context, _, _ string) (net.Conn, error) {
			var unixDialer net.Dialer
			conn, err := unixDialer.DialContext(dialContext, "unix", socketPath)
			if err != nil {
				return nil, err
			}
			return &contextWriteConn{Conn: conn, ctx: context.Background()}, nil
		},
	}
	connection, response, err := dialer.DialContext(ctx, "ws://localhost/", nil)
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return nil, fmt.Errorf("connect App Server Unix WebSocket: %w", err)
	}
	return &websocketTransport{connection: connection, writer: connection.UnderlyingConn().(*contextWriteConn)}, nil
}

func validatePrivateUnixSocket(socketPath string) error {
	if socketPath == "" || !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath || len(socketPath) > maximumUnixSocketPath {
		return errors.New("App Server socket path must be short, canonical, and absolute")
	}
	parent := filepath.Dir(socketPath)
	if err := validatePrivateSocketDirectory(parent); err != nil {
		return errors.New("App Server socket directory must be private and owned by the current user")
	}
	socketInfo, err := os.Lstat(socketPath)
	if err != nil || !ownedByCurrentUser(socketInfo) {
		return errors.New("App Server endpoint must be a private Unix socket owned by the current user")
	}
	if socketInfo.Mode()&os.ModeSymlink != 0 {
		resolved, resolveErr := filepath.EvalSymlinks(socketPath)
		if resolveErr != nil || !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved || resolved == socketPath ||
			validatePrivateSocketDirectory(filepath.Dir(resolved)) != nil {
			return errors.New("App Server socket link target must be in a private same-user directory")
		}
		socketInfo, err = os.Lstat(resolved)
	}
	if err != nil || socketInfo.Mode()&os.ModeSocket == 0 || socketInfo.Mode().Perm()&0o077 != 0 || !ownedByCurrentUser(socketInfo) {
		return errors.New("App Server endpoint must be a private Unix socket owned by the current user")
	}
	return nil
}

func validatePrivateSocketDirectory(parent string) error {
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return errors.New("socket directory must be canonical")
	}
	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !ownedByCurrentUser(info) {
		return errors.New("socket directory must be private and owned by the current user")
	}
	return nil
}

func ownedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

func (transport *websocketTransport) ReadMessage() ([]byte, error) {
	if transport == nil || transport.connection == nil {
		return nil, errors.New("WebSocket transport is unavailable")
	}
	messageType, message, err := transport.connection.ReadMessage()
	if err != nil {
		return nil, err
	}
	if messageType != websocket.TextMessage || len(message) == 0 {
		return nil, errors.New("App Server WebSocket returned an invalid message")
	}
	return message, nil
}

func (transport *websocketTransport) WriteMessage(ctx context.Context, message []byte) error {
	if transport == nil || transport.connection == nil {
		return errors.New("WebSocket transport is unavailable")
	}
	if len(message) == 0 {
		return errors.New("invalid WebSocket message size")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	transport.writer.setContext(ctx)
	defer transport.writer.setContext(context.Background())
	return transport.connection.WriteMessage(websocket.TextMessage, message)
}

func (transport *websocketTransport) Close() error {
	if transport == nil || transport.connection == nil {
		return nil
	}
	_ = transport.connection.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(250*time.Millisecond))
	return transport.connection.Close()
}

var _ messageTransport = (*websocketTransport)(nil)

// Gorilla installs its own deadline immediately before flushing each frame.
// Apply the request context at the underlying Write, after that installation,
// so cancellation cannot be overwritten by a later frame flush. The WebSocket
// connection serializes frame writes, including automatic control replies.
type contextWriteConn struct {
	net.Conn
	mu            sync.Mutex
	ctx           context.Context
	frameDeadline time.Time
}

func (c *contextWriteConn) setContext(ctx context.Context) {
	c.mu.Lock()
	c.ctx = ctx
	c.mu.Unlock()
}
func (c *contextWriteConn) SetWriteDeadline(deadline time.Time) error {
	c.mu.Lock()
	c.frameDeadline = deadline
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(deadline)
}
func (c *contextWriteConn) Write(frame []byte) (int, error) {
	c.mu.Lock()
	ctx, deadline := c.ctx, c.frameDeadline
	c.mu.Unlock()
	// A control frame can already have a shorter deadline (for example Close).
	// A usage context may shorten that bound, but must never extend it.
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	return writeNativeContext(ctx, c.Conn, frame)
}

func unixIdentity(path string) (uint64, uint64, error) {
	// Codex may expose a private Unix socket through a private symlink. Pin
	// the socket itself, not the symlink inode, so retargeting is detected.
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("Unix identity is unavailable")
	}
	return uint64(stat.Dev), stat.Ino, nil
}

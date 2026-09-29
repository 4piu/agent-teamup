//go:build linux

package codex

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
)

const maximumUnixSocketPath = 103

type websocketTransport struct {
	connection *websocket.Conn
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
			return unixDialer.DialContext(dialContext, "unix", socketPath)
		},
	}
	connection, response, err := dialer.DialContext(ctx, "ws://localhost/", nil)
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return nil, fmt.Errorf("connect App Server Unix WebSocket: %w", err)
	}
	connection.SetReadLimit(maximumLine)
	return &websocketTransport{connection: connection}, nil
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
	if messageType != websocket.TextMessage || len(message) == 0 || len(message) > maximumLine {
		return nil, errors.New("App Server WebSocket returned an invalid message")
	}
	return message, nil
}

func (transport *websocketTransport) WriteMessage(message []byte) error {
	if transport == nil || transport.connection == nil {
		return errors.New("WebSocket transport is unavailable")
	}
	if len(message) == 0 || len(message) > maximumLine {
		return errors.New("invalid WebSocket message size")
	}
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

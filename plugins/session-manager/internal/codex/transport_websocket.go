package codex

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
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

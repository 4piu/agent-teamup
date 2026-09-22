//go:build linux

package codex

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestUnixWebSocketTransportRoundTrip(t *testing.T) {
	server := newWebSocketTestServer(t, func(connection *websocket.Conn) {
		messageType, message, err := connection.ReadMessage()
		if err != nil || messageType != websocket.TextMessage || string(message) != `{"id":1,"method":"initialize"}` {
			return
		}
		_ = connection.WriteMessage(websocket.TextMessage, []byte(`{"id":1,"result":{}}`))
	})
	transport, err := dialUnixWebSocket(testContext(t), server.socketPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	if err = transport.WriteMessage([]byte(`{"id":1,"method":"initialize"}`)); err != nil {
		t.Fatal(err)
	}
	response, err := transport.ReadMessage()
	if err != nil || string(response) != `{"id":1,"result":{}}` {
		t.Fatalf("response=%q err=%v", response, err)
	}
}

func TestUnixWebSocketTransportSupportsTwoIndependentClients(t *testing.T) {
	connections := make(chan *websocket.Conn, 2)
	release := make(chan struct{})
	defer close(release)
	server := newWebSocketTestServer(t, func(connection *websocket.Conn) {
		connections <- connection
		<-release
	})
	first, err := dialUnixWebSocket(testContext(t), server.socketPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := dialUnixWebSocket(testContext(t), server.socketPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	firstServer := <-connections
	secondServer := <-connections
	for _, connection := range []*websocket.Conn{firstServer, secondServer} {
		if err = connection.WriteMessage(websocket.TextMessage, []byte(`{"method":"thread/status/changed","params":{}}`)); err != nil {
			t.Fatal(err)
		}
	}
	for index, transport := range []messageTransport{first, second} {
		message, readErr := transport.ReadMessage()
		if readErr != nil || !bytes.Contains(message, []byte(`thread/status/changed`)) {
			t.Fatalf("client %d message=%q err=%v", index, message, readErr)
		}
	}
}

func TestUnixWebSocketTransportRejectsUnsafeEndpoints(t *testing.T) {
	private := privateDir(t)
	regular := filepath.Join(private, "regular")
	if err := os.WriteFile(regular, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dialUnixWebSocket(testContext(t), regular, time.Second); err == nil {
		t.Fatal("regular endpoint was accepted")
	}
	server := newWebSocketTestServer(t, func(*websocket.Conn) {})
	if err := os.Chmod(server.socketPath, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := dialUnixWebSocket(testContext(t), server.socketPath, time.Second); err == nil {
		t.Fatal("world-accessible endpoint was accepted")
	}
	insecureParent := t.TempDir()
	if err := os.Chmod(insecureParent, 0o755); err != nil {
		t.Fatal(err)
	}
	listener, socketPath := listenTestUnixSocket(t, insecureParent)
	defer listener.Close()
	if err := os.Chmod(socketPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dialUnixWebSocket(testContext(t), socketPath, time.Second); err == nil {
		t.Fatal("endpoint in non-private directory was accepted")
	}
}

func TestUnixWebSocketTransportRejectsInvalidFrames(t *testing.T) {
	for _, test := range []struct {
		name        string
		messageType int
		message     []byte
	}{
		{name: "binary", messageType: websocket.BinaryMessage, message: []byte(`{"id":1}`)},
		{name: "empty", messageType: websocket.TextMessage, message: nil},
		{name: "oversized", messageType: websocket.TextMessage, message: bytes.Repeat([]byte{'x'}, maximumLine+1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newWebSocketTestServer(t, func(connection *websocket.Conn) {
				_ = connection.WriteMessage(test.messageType, test.message)
			})
			transport, err := dialUnixWebSocket(testContext(t), server.socketPath, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer transport.Close()
			if _, err = transport.ReadMessage(); err == nil {
				t.Fatal("invalid frame was accepted")
			}
		})
	}
}

func TestUnixWebSocketTransportRejectsHandshakeFailure(t *testing.T) {
	private := privateDir(t)
	listener, socketPath := listenTestUnixSocket(t, private)
	if err := os.Chmod(socketPath, 0o600); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		http.Error(response, "no upgrade", http.StatusBadRequest)
	})}
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
	})
	go func() { _ = server.Serve(listener) }()
	if _, err := dialUnixWebSocket(testContext(t), socketPath, time.Second); err == nil || !strings.Contains(err.Error(), "connect App Server Unix WebSocket") {
		t.Fatalf("handshake error=%v", err)
	}
}

type webSocketTestServer struct {
	socketPath string
	server     *http.Server
	listener   net.Listener
}

func newWebSocketTestServer(t *testing.T, connected func(*websocket.Conn)) *webSocketTestServer {
	t.Helper()
	listener, socketPath := listenTestUnixSocket(t, privateDir(t))
	if err := os.Chmod(socketPath, 0o600); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	result := &webSocketTestServer{socketPath: socketPath, listener: listener}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	result.server = &http.Server{Handler: http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		connection, err := upgrader.Upgrade(response, request, nil)
		if err != nil {
			return
		}
		defer connection.Close()
		connected(connection)
	})}
	go func() { _ = result.server.Serve(listener) }()
	t.Cleanup(func() {
		shutdownContext, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = result.server.Shutdown(shutdownContext)
		_ = result.listener.Close()
	})
	return result
}

func listenTestUnixSocket(t *testing.T, directory string) (net.Listener, string) {
	t.Helper()
	socketPath := filepath.Join(directory, "app-server.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	return listener, socketPath
}

func TestWebSocketTransportWriteValidation(t *testing.T) {
	transport := &websocketTransport{}
	if err := transport.WriteMessage([]byte(`{}`)); err == nil {
		t.Fatal("write without connection was accepted")
	}
	if _, err := transport.ReadMessage(); err == nil {
		t.Fatal("read without connection was accepted")
	}
	if err := transport.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := dialUnixWebSocket(context.Background(), "relative", time.Second); err == nil {
		t.Fatal("relative endpoint was accepted")
	}
	if _, err := dialUnixWebSocket(context.Background(), strings.Repeat("/x", maximumUnixSocketPath), time.Second); err == nil {
		t.Fatal("long endpoint was accepted")
	}
}

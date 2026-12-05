//go:build linux || darwin

package codex

import (
	"bytes"
	"context"
	"io"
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
	if err = transport.WriteMessage(context.Background(), []byte(`{"id":1,"method":"initialize"}`)); err != nil {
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

func TestUnixWebSocketTransportPreservesLargeNativeInputAndHistory(t *testing.T) {
	payload := []byte(`{"id":1,"result":{"history":"` + strings.Repeat("complete original text ", 60000) + `"}}`)
	server := newWebSocketTestServer(t, func(connection *websocket.Conn) {
		kind, input, err := connection.ReadMessage()
		if err != nil || kind != websocket.TextMessage || !bytes.Equal(input, payload) {
			return
		}
		_ = connection.WriteMessage(websocket.TextMessage, input)
	})
	transport, err := dialUnixWebSocket(testContext(t), server.socketPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	if err := transport.WriteMessage(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	response, err := transport.ReadMessage()
	if err != nil || !bytes.Equal(response, payload) {
		t.Fatalf("full native envelope was capped: received=%d expected=%d err=%v", len(response), len(payload), err)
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
	insecureParent := privateDir(t)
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

func TestPrivateUnixSocketLinkValidation(t *testing.T) {
	linkDirectory := privateDir(t)
	targetDirectory := privateDir(t)
	listener, target := listenTestUnixSocket(t, targetDirectory)
	defer listener.Close()
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDirectory, "app.sock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := validatePrivateUnixSocket(link); err != nil {
		t.Fatalf("private same-user socket link rejected: %v", err)
	}
	if err := os.Chmod(target, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := validatePrivateUnixSocket(link); err == nil {
		t.Fatal("socket link to world-accessible target was accepted")
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	firstDevice, firstInode, err := unixIdentity(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	insecureDirectory := privateDir(t)
	if err := os.Chmod(insecureDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	insecureListener, insecureTarget := listenTestUnixSocket(t, insecureDirectory)
	defer insecureListener.Close()
	if err := os.Symlink(insecureTarget, link); err != nil {
		t.Fatal(err)
	}
	if err := validatePrivateUnixSocket(link); err == nil {
		t.Fatal("socket link into non-private directory was accepted")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	secondListener, secondTarget := listenTestUnixSocket(t, privateDir(t))
	defer secondListener.Close()
	if err := os.Chmod(secondTarget, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondTarget, link); err != nil {
		t.Fatal(err)
	}
	secondDevice, secondInode, err := unixIdentity(link)
	if err != nil {
		t.Fatal(err)
	}
	if firstDevice == secondDevice && firstInode == secondInode {
		t.Fatal("socket identity did not change when the link target changed")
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
	if err := transport.WriteMessage(context.Background(), []byte(`{}`)); err == nil {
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

func TestUsageWriteBoundWebSocketBackpressure(t *testing.T) {
	release := make(chan struct{})
	result := make(chan error, 1)
	server := newWebSocketTestServer(t, func(c *websocket.Conn) {
		<-release
		c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		_, _, err := c.ReadMessage()
		result <- err
	})
	transport, err := dialUnixWebSocket(testContext(t), server.socketPath, time.Second)
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	defer transport.Close()
	payload := bytes.Repeat([]byte("x"), 8<<20)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- transport.WriteMessage(ctx, payload) }()
	select {
	case err := <-returned:
		if err == nil {
			close(release)
			t.Fatal("stalled peer accepted entire frame")
		}
	case <-time.After(2 * time.Second):
		transport.Close()
		close(release)
		<-returned
		t.Fatal("WebSocket native write exceeded context")
	}
	// Releasing peer backpressure after the call returns cannot complete an
	// abandoned frame. The connection wasn't closed to interrupt the write.
	close(release)
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("timed-out frame completed after return")
		}
	case <-time.After(time.Second):
		t.Fatal("peer read did not finish")
	}
}

func TestUsageWriteBoundWebSocketCancellation(t *testing.T) {
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writer := &contextWriteConn{Conn: local, ctx: ctx}
	returned := make(chan error, 1)
	go func() { _, err := writer.Write([]byte("request")); returned <- err }()
	// Accepting only one byte leaves the physical socket write blocked.
	if n, err := peer.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	cancel()
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("cancelled write succeeded")
		}
	case <-time.After(time.Second):
		local.Close()
		<-returned
		t.Fatal("socket cancellation stuck")
	}
	// A later context-free write is not poisoned by a late deadline callback.
	writer.setContext(context.Background())
	go func() { _, err := writer.Write([]byte("next")); returned <- err }()
	peer.SetReadDeadline(time.Now().Add(time.Second))
	got := make([]byte, 4)
	if _, err := io.ReadFull(peer, got); err != nil || string(got) != "next" {
		t.Fatal(string(got), err)
	}
	if err := <-returned; err != nil {
		t.Fatal(err)
	}
}

func TestUsageWriteBoundWebSocketKeepsEarlierFrameDeadline(t *testing.T) {
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	writer := &contextWriteConn{Conn: local, ctx: ctx}
	writer.SetWriteDeadline(time.Now().Add(10 * time.Millisecond))
	returned := make(chan error, 1)
	go func() { _, err := writer.Write([]byte("control")); returned <- err }()
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("blocked control frame succeeded")
		}
	case <-time.After(time.Second):
		local.Close()
		<-returned
		t.Fatal("usage extended control frame deadline")
	}
	if ctx.Err() != nil {
		t.Fatal("outer usage deadline expired")
	}
}

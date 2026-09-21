package discord

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestGatewayDialerEnforcesInboundMessageLimit(t *testing.T) {
	const limit int64 = 1024
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		connection, err := upgrader.Upgrade(writer, request, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer connection.Close()
		if err := connection.WriteMessage(websocket.TextMessage, []byte(strings.Repeat("x", int(limit)+1))); err != nil {
			t.Errorf("write oversized message: %v", err)
		}
	}))
	defer server.Close()

	connection, _, err := newGatewayDialer(limit).Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if _, _, err := connection.ReadMessage(); !errors.Is(err, websocket.ErrReadLimit) {
		t.Fatalf("oversized Gateway message error = %v, want %v", err, websocket.ErrReadLimit)
	}
}

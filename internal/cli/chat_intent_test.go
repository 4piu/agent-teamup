package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// chatIntentServer records the Teamup-Intent of each request on a unix socket.
func chatIntentServer(t *testing.T) (string, <-chan []string) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan []string, 8)
	server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		seen <- request.Header.Values(chatIntentHeader)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"session":{"expires_at":"` + time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano) + `"}}`))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return socket, seen
}

// newChatAPIClient dials with peer verification, which a plain test socket
// cannot pass, so these tests swap in a plain unix dialer.
func plainChatClient(socket, intent string) *chatAPIClient {
	client := newChatAPIClient(socket, intent)
	client.http.Transport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return client
}

func TestChatClientIntent(t *testing.T) {
	socket, seen := chatIntentServer(t)
	ctx := context.Background()
	expect := func(want string) {
		t.Helper()
		if got := <-seen; len(got) != 1 || got[0] != want {
			t.Fatalf("intent = %v, want %s", got, want)
		}
	}
	finite := plainChatClient(socket, chatIntentUse)
	if _, _, err := finite.request(ctx, http.MethodGet, "/v1/members", nil, "h", nil); err != nil {
		t.Fatal(err)
	}
	expect(chatIntentUse)
	// The keepalive heartbeat is passive even on a use client.
	if _, err := finite.heartbeat(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	expect(chatIntentPassive)
	reconnect := plainChatClient(socket, chatIntentPassive)
	if _, _, err := reconnect.request(ctx, http.MethodGet, "/v1/snapshot", nil, "h", nil); err != nil {
		t.Fatal(err)
	}
	expect(chatIntentPassive)
	if _, _, err := (&chatAPIClient{http: plainChatClient(socket, "").http}).request(ctx, http.MethodGet, "/v1/members", nil, "h", nil); err != nil {
		t.Fatal(err)
	}
	expect(chatIntentUse)
}

func TestChatBootstrapRetriesTheGateRefusal(t *testing.T) {
	refused := &sequenceTransport{steps: []transportStep{{
		status: http.StatusServiceUnavailable,
		body:   `{"error":{"code":"not_admitted_draining","message":"server is draining; the request was not admitted","details":{}}}`,
	}}}
	ready := &sequenceTransport{steps: []transportStep{{
		status: http.StatusCreated,
		body:   `{"session_handle":"new-handle","session":{"expires_at":"2030-01-01T00:00:00Z"}}`,
	}}}
	acquisitions := 0
	client, session, err := bootstrapChatClient(context.Background(), true, func(context.Context) (*chatAPIClient, error) {
		acquisitions++
		if acquisitions == 1 {
			return &chatAPIClient{http: &http.Client{Transport: refused}}, nil
		}
		return &chatAPIClient{http: &http.Client{Transport: ready}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client.close()
	if acquisitions != 2 || refused.calls != 1 || ready.calls != 1 || session.Handle != "new-handle" {
		t.Fatalf("acquisitions=%d refused=%d ready=%d", acquisitions, refused.calls, ready.calls)
	}
}

func TestWatchReconnectWaitsThroughAbsenceAfterRejectedSession(t *testing.T) {
	ready := &sequenceTransport{steps: []transportStep{{
		status: http.StatusCreated,
		body:   `{"session_handle":"fresh","session":{"expires_at":"2030-01-01T00:00:00Z"}}`,
	}}}
	probes := 0
	client, session, err := reconnectWatch(context.Background(), true, func(context.Context) (*chatAPIClient, error) {
		probes++
		if probes <= 3 {
			return nil, fmt.Errorf("the project server is not running: %w", runtimecore.ErrNotRunning)
		}
		return &chatAPIClient{http: &http.Client{Transport: ready}, intent: chatIntentPassive}, nil
	})
	if err != nil || client == nil || session == nil || session.Handle != "fresh" || probes != 4 || ready.calls != 1 {
		t.Fatalf("reconnect: err=%v probes=%d calls=%d session=%v", err, probes, ready.calls, session)
	}
	client.close()

	// An ambiguous bootstrap (transport failure after the request was sent)
	// is returned, not replayed.
	transport := &recordingTransport{}
	acquisitions := 0
	_, _, err = reconnectWatch(context.Background(), true, func(context.Context) (*chatAPIClient, error) {
		acquisitions++
		return &chatAPIClient{http: &http.Client{Transport: transport}, intent: chatIntentPassive}, nil
	})
	if !errors.Is(err, errLocalAPITransport) || acquisitions != 1 || transport.calls != 1 {
		t.Fatalf("ambiguous bootstrap: err=%v acquisitions=%d calls=%d", err, acquisitions, transport.calls)
	}

	// A cancelled watch stops waiting.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := reconnectWatch(ctx, true, func(context.Context) (*chatAPIClient, error) {
		return nil, runtimecore.ErrNotRunning
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled reconnect = %v", err)
	}
}

// Reading the room is never activity; only commands that change it are uses.
func TestReadOnlyChatCommandsArePassive(t *testing.T) {
	for _, command := range []string{"members", "channels", "snapshot", "history", "inbox", "show", "settings"} {
		if !readOnlyChat(chatOptions{command: command}) {
			t.Errorf("%s is a use", command)
		}
	}
	for _, command := range []string{"send", "acknowledge", "delete-channel", "dismiss"} {
		if readOnlyChat(chatOptions{command: command}) {
			t.Errorf("%s is passive", command)
		}
	}
	change := chatOptions{command: "settings", values: map[string][]string{"allow-dismissed-rejoin": {"on"}}}
	if readOnlyChat(change) {
		t.Error("a settings change is passive")
	}
}

// An explicit acknowledge is a use, recorded by its use-intent bootstrap; the
// acknowledgment POST itself is passive, a drain finalizer.
func TestAcknowledgeSendsPassiveIntent(t *testing.T) {
	socket, seen := chatIntentServer(t)
	client := plainChatClient(socket, chatIntentUse)
	// The fixture answers every request with a heartbeat document, which is
	// no acknowledgment response; only the request's intent matters here.
	_, _ = client.acknowledge(context.Background(), []string{"msg_x"}, chatSession{Handle: "h", MemberID: "mem_h"})
	if got := <-seen; len(got) != 1 || got[0] != chatIntentPassive {
		t.Fatalf("acknowledge intent = %v, want passive", got)
	}
}

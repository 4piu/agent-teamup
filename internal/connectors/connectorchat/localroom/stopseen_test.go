package localroom

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// Real repository and HTTP handler; only the endpoint belongs to the test.
func TestStopSeenHeartbeatDuringDrainKeepsSession(t *testing.T) {
	var bootstraps atomic.Int32
	room, repo, ready, _ := mailboxCoreRoomsObserved(t, func(r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/v1/sessions/agent" {
			bootstraps.Add(1)
		}
	})
	// Bound the scenario after storage/server setup, which is slower under -race.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	channels, err := repo.ListChannels(ctx, chat.EventViewer{})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := room.Send(ctx, connectorchat.SendRequest{IdempotencyKey: "stopseen", ChannelID: channels[0].ID, RecipientMemberIDs: []string{room.Attachment().MemberID}, Text: "whole message", Priority: "normal"})
	if err != nil {
		t.Fatal(err)
	}
	id := sent["message"].(map[string]any)["id"].(string)
	generation, initial := room.SessionGeneration(), bootstraps.Load()
	if !repo.BeginDrain() {
		t.Fatal("could not begin drain")
	}
	ready.Store(false)
	err = room.do(connectorchat.Passive(ctx), http.MethodPost, "/v1/session:heartbeat", nil, nil, nil)
	if APIErrorCode(err) != "server_stopping" {
		t.Fatalf("heartbeat = %v", err)
	}
	// Give an erroneously signalled actor a bounded opportunity to retire.
	// The positive oracle below is the real Seen receipt and stored read state.
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	<-timer.C
	seen, err := room.MarkSeen(ctx, []string{id})
	if err != nil || len(seen.Items) != 1 || seen.Items[0].SeenAt == nil {
		t.Fatalf("Seen during drain = %+v, %v", seen, err)
	}
	message, err := repo.GetMessageFor(ctx, chat.EventViewer{}, id)
	if err != nil || len(message.ReadState) != 1 || message.ReadState[0].SeenAt == nil {
		t.Fatalf("stored Seen = %+v, %v", message, err)
	}
	if room.SessionGeneration() != generation || bootstraps.Load() != initial {
		t.Fatalf("generation %d -> %d, bootstraps %d -> %d", generation, room.SessionGeneration(), initial, bootstraps.Load())
	}
}

// This case runs the real actor with a held stream and blocks the successor bootstrap
// so duplicate and retired triggers can be checked at the retirement boundary.
func TestStopSeenConnectedTriggerTable(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		status             int
		code, trigger      string
	}{
		{"heartbeat-stopping", "POST", "/v1/session:heartbeat", 503, "server_stopping", ""},
		{"read-stopping", "GET", "/v1/project?secret=not-logged", 503, "server_stopping", ""},
		{"write-stopping", "POST", "/v1/messages", 503, "server_stopping", ""},
		{"seen-unavailable", "POST", "/v1/inbox:seen", 503, "unavailable", ""},
		{"unauthorized", "GET", "/v1/project?secret=not-logged", 401, "unauthorized", "GET /v1/project answered 401 unauthorized"},
		{"unknown", "POST", "/v1/messages", 409, "session_unknown", "POST /v1/messages answered 409 session_unknown"},
		{"stream-end", "", "", 0, "", "the event stream ended"},
		{"heartbeat-transport", "", "", 0, "", `a heartbeat failed: Post "http://teamup.local/v1/session:heartbeat": socket lost`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var attaches atomic.Int32
			opened, issued, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			reader, writer := io.Pipe()
			defer writer.Close()
			var released sync.Once
			unblock := func() { released.Do(func() { close(release) }) }
			defer unblock()
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/v1/events":
					res := responseWith(200, "")
					res.Header.Set("Content-Type", "text/event-stream")
					res.Body = reader
					close(opened)
					return res, nil
				case "/v1/sessions/agent":
					attaches.Add(1)
					close(issued)
					select {
					case <-release:
					case <-req.Context().Done():
					}
					return nil, errors.New("offline")
				case "/v1/session:heartbeat":
					if tc.name == "heartbeat-transport" {
						return nil, errors.New("socket lost")
					}
				case "/v1/session":
					return responseWith(204, ""), nil
				}
				return responseWith(tc.status, `{"error":{"code":"`+tc.code+`"}}`), nil
			})}
			room := testRoom(client)
			room.options.ProjectRoot = t.TempDir()
			room.ctx = ctx
			room.cancel = cancel
			room.connectSession = func(context.Context, Options) (*http.Client, error) { return client, nil }
			room.group.Add(1)
			go func() { defer room.group.Done(); room.connectionLoop(ctx) }()
			defer func() { cancel(); unblock(); _ = room.Close(context.Background()) }()
			<-opened
			waitDormant(t, "connected stream", room.Connected)
			if tc.name == "stream-end" {
				_ = writer.Close()
			} else if tc.name == "heartbeat-transport" || tc.method == "POST" && tc.path == "/v1/session:heartbeat" {
				room.heartbeatOnce(ctx, make(map[string]bool))
			} else {
				err := room.do(ctx, tc.method, tc.path, nil, nil, nil)
				if APIErrorCode(err) != tc.code {
					t.Fatalf("request = %v", err)
				}
			}
			if tc.trigger == "" {
				// No signal can reach the actor for a refusal that keeps its session.
				room.mu.RLock()
				signals := len(room.connectionSignal)
				room.mu.RUnlock()
				if signals != 0 || room.SessionGeneration() != 1 || attaches.Load() != 0 {
					t.Fatal("refusal triggered reconnect")
				}
				for _, line := range room.RecentProblems() {
					if strings.Contains(line, "Reconnecting") {
						t.Fatal(line)
					}
				}
				return
			}
			select {
			case <-issued:
			case <-time.After(3 * time.Second):
				t.Fatal("no bootstrap")
			}
			room.signalConnection(1, "duplicate")
			room.signalConnection(room.SessionGeneration(), "already reconnecting")
			if err := room.observeEvent(ctx, session{generation: 1}, serverEvent{kind: "connection.closed", data: `{"reason":"replaced"}`}); err != nil || room.isClosed() {
				t.Fatalf("old replaced = %v", err)
			}
			lines := room.RecentProblems()
			count := 0
			for _, line := range lines {
				// A reconnect is one process continuing: it adds no session-end line.
				if strings.Contains(line, "Closing room session") || strings.Contains(line, "Stopped serving the room") {
					t.Fatal(line)
				}
				if strings.Contains(line, "Reconnecting") {
					count++
					if !strings.HasSuffix(line, "Reconnecting from session 1: "+tc.trigger+".") {
						t.Fatal(line)
					}
				}
			}
			if count != 1 || attaches.Load() != 1 {
				t.Fatalf("reconnect lines=%d bootstraps=%d", count, attaches.Load())
			}
		})
	}
}

func TestStopSeenHeartbeatRefusalDiagnostics(t *testing.T) {
	replies := []int{503, 503, 503, 204, 503}
	room := testRoom(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/v1/session:heartbeat" {
			return responseWith(204, ""), nil
		}
		status := replies[0]
		replies = replies[1:]
		return responseWith(status, `{"error":{"code":"server_stopping"}}`), nil
	})})
	room.options.ProjectRoot = t.TempDir()
	defer room.closeDiagnosticLog()
	refusals := make(map[string]bool)
	for range 5 {
		room.heartbeatOnce(context.Background(), refusals)
	}
	lines := room.RecentProblems()
	if len(lines) != 2 {
		t.Fatalf("diagnostics=%v", lines)
	}
	for _, line := range lines {
		if !strings.HasSuffix(line, "Heartbeat refused: 503 server_stopping.") {
			t.Fatal(line)
		}
	}
}

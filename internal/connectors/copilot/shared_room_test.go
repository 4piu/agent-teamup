package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/settings"
)

// sharedRoomOptions describes the bootstrap the fixture server answers with,
// and the contexts the room is built under.
type sharedRoomOptions struct {
	memberID     string
	channelIDs   []string
	instructions []instruction
	roomPolicy   *connectorchat.RoomInstructions
	// lifetime owns the room (default Background); setup bounds only its
	// construction (default a passive Background).
	lifetime context.Context
	setup    context.Context
}

// roomFixture is the test-owned server side of one room. It serves the
// shared engine's session traffic itself and passes every other request to
// transport, which a test may replace.
type roomFixture struct {
	mu         sync.Mutex
	transport  http.RoundTripper
	bootstraps int
	handle     string
	revoked    map[string]bool
	dismissed  bool
	statuses   [][]byte
	sessionID  string
	wakes      chan string
}

var roomFixtures sync.Map // *copilotRoom -> *roomFixture

// newTransportRoom builds a real Copilot room, through its public constructor,
// on a test-owned Unix server. The server answers the shared engine's own
// session traffic (bootstrap, events) and passes every other request to
// transport, as the room tests' fakes expect. A transport 404 for the
// snapshot, agent status or session close is answered from the bootstrap.
func newTransportRoom(t *testing.T, transport http.RoundTripper, options sharedRoomOptions) *copilotRoom {
	t.Helper()
	room, err := buildTransportRoom(t, transport, options)
	if err != nil {
		t.Fatal(err)
	}
	return room
}

// buildTransportRoom is newTransportRoom returning the constructor's error.
func buildTransportRoom(t *testing.T, transport http.RoundTripper, options sharedRoomOptions) (*copilotRoom, error) {
	t.Helper()
	if options.memberID == "" {
		options.memberID = "mem_00000000000000000000000008"
	}
	if options.channelIDs == nil {
		options.channelIDs = []string{"chn_00000000000000000000000040"}
	}
	if options.lifetime == nil {
		options.lifetime = context.Background()
	}
	if options.setup == nil {
		options.setup = connectorchat.Passive(context.Background())
	}
	cohorts := []map[string]any{}
	for _, channel := range options.channelIDs {
		cohorts = append(cohorts, map[string]any{"channel_id": channel, "member_ids": []string{options.memberID}})
	}
	fallbackSnapshot := map[string]any{"through_sequence": 0, "send_wait_timeout_ms": 1000,
		"cohorts": cohorts, "instructions": options.instructions}
	var roomID string
	policy := func() *connectorchat.RoomInstructions {
		if options.roomPolicy != nil {
			return options.roomPolicy
		}
		return &connectorchat.RoomInstructions{RoomID: roomID}
	}
	fixture := &roomFixture{transport: transport, revoked: map[string]bool{}, wakes: make(chan string, 8)}
	var records roomtest.ClientRecords
	server := roomtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		handle := strings.TrimPrefix(r.Header.Get("Authorization"), "TeamupSession ")
		fixture.mu.Lock()
		dismissed, revoked, transport := fixture.dismissed, fixture.revoked[handle], fixture.transport
		fixture.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/agent":
			if dismissed {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"member_dismissed","message":"dismissed"}}`))
				return
			}
			fixture.mu.Lock()
			fixture.bootstraps++
			fixture.handle = "fixture-handle"
			if fixture.bootstraps > 1 {
				fixture.handle = fmt.Sprintf("fixture-handle-%d", fixture.bootstraps)
			}
			fixture.sessionID = fmt.Sprintf("ses_fixture%d", fixture.bootstraps)
			snapshot, _ := settings.NewSnapshot(settings.Defaults())
			bootstrap, _ := json.Marshal(map[string]any{
				"room_instructions": policy(),
				"session_handle":    fixture.handle, "session": map[string]any{"id": fixture.sessionID},
				"member":      map[string]any{"id": options.memberID, "authority_epoch": 1},
				"channel_ids": options.channelIDs, "instructions": options.instructions, "settings": snapshot,
			})
			fixture.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(bootstrap)
			return
		case revoked && r.Method != http.MethodDelete:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"revoked"}}`))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			for {
				select {
				case <-r.Context().Done():
					return
				case data := <-fixture.wakes:
					_, _ = fmt.Fprintf(w, "event: mailbox.wake\ndata: %s\n\n", data)
					w.(http.Flusher).Flush()
				}
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		if r.Method == http.MethodPut && r.URL.Path == "/v1/session/agent-status" {
			fixture.mu.Lock()
			fixture.statuses = append(fixture.statuses, body)
			fixture.mu.Unlock()
		}
		outgoing := r.Clone(r.Context())
		outgoing.RequestURI = ""
		outgoing.Body = io.NopCloser(strings.NewReader(string(body)))
		response, err := transport.RoundTrip(outgoing)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusNotFound {
			outgoing.Body = io.NopCloser(strings.NewReader(string(body)))
			if recordResponse, handled := records.RoundTrip(outgoing); handled {
				for name, values := range recordResponse.Header {
					w.Header()[name] = values
				}
				w.WriteHeader(recordResponse.StatusCode)
				_, _ = io.Copy(w, recordResponse.Body)
				_ = recordResponse.Body.Close()
				return
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/snapshot":
				document := make(map[string]any, len(fallbackSnapshot)+1)
				for key, value := range fallbackSnapshot {
					document[key] = value
				}
				document["room_instructions"] = policy()
				_ = json.NewEncoder(w).Encode(document)
				return
			case r.Method == http.MethodPut && r.URL.Path == "/v1/session/agent-status":
				_, _ = w.Write([]byte(`{}`))
				return
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/session":
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		for name, values := range response.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.StatusCode)
		if r.Method == http.MethodGet && r.URL.Path == "/v1/snapshot" && response.StatusCode == http.StatusOK {
			var document map[string]any
			data, _ := io.ReadAll(response.Body)
			if json.Unmarshal(data, &document) == nil && document != nil {
				if _, present := document["room_instructions"]; !present {
					document["room_instructions"] = policy()
				}
				_ = json.NewEncoder(w).Encode(document)
			} else {
				_, _ = w.Write(data)
			}
			return
		}
		_, _ = io.Copy(w, response.Body)
	}))
	roomID = server.ProjectID
	room, err := newCopilotRoomWithSetup(options.lifetime, options.setup,
		server.ProjectRoot, testCopilotSession, server.ProjectID)
	if err != nil {
		return nil, err
	}
	roomFixtures.Store(room, fixture)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = room.Close(ctx)
		roomFixtures.Delete(room)
	})
	return room, nil
}

// newTransportRoomWithLifetime is newTransportRoom with the room owned by
// lifetime, as an owner factory builds it.
func newTransportRoomWithLifetime(t *testing.T, lifetime context.Context, transport http.RoundTripper, options sharedRoomOptions) *copilotRoom {
	t.Helper()
	options.lifetime = lifetime
	return newTransportRoom(t, transport, options)
}

func fixtureOf(t *testing.T, room *copilotRoom) *roomFixture {
	t.Helper()
	value, ok := roomFixtures.Load(room)
	if !ok {
		t.Fatal("room was not built by newTransportRoom")
	}
	return value.(*roomFixture)
}

// setRoomTransport replaces the transport behind the room's fixture server.
func setRoomTransport(t *testing.T, room *copilotRoom, transport http.RoundTripper) {
	t.Helper()
	fixture := fixtureOf(t, room)
	fixture.mu.Lock()
	fixture.transport = transport
	fixture.mu.Unlock()
}

// replaceSession revokes the room's current session, as a server restart
// does. The next (passive) request fails and wakes the dormant loop, which
// reattaches.
func replaceSession(t *testing.T, room *copilotRoom) {
	t.Helper()
	fixture := fixtureOf(t, room)
	before := room.SessionGeneration()
	fixture.mu.Lock()
	fixture.revoked[fixture.handle] = true
	fixture.mu.Unlock()
	_ = room.RefreshContext(connectorchat.Passive(context.Background()))
	waitFor(t, "reattachment", func() bool { return room.SessionGeneration() != before })
}

// dismissRoom dismisses the room's member: its session is revoked and the
// server refuses reattachment, so the dormant loop woken by the next request
// fences the room with ErrMemberDismissed.
func dismissRoom(t *testing.T, room *copilotRoom) {
	t.Helper()
	fixture := fixtureOf(t, room)
	fixture.mu.Lock()
	fixture.dismissed = true
	fixture.revoked[fixture.handle] = true
	fixture.mu.Unlock()
	_ = room.RefreshContext(connectorchat.Passive(context.Background()))
	waitFor(t, "dismissal", func() bool { return errors.Is(room.TerminalCause(), localroom.ErrMemberDismissed) })
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// sendWake streams one wake-up for the current session.
func (fixture *roomFixture) sendWake(t *testing.T, memberID, kind, sender string) {
	t.Helper()
	fixture.mu.Lock()
	sessionID := fixture.sessionID
	fixture.mu.Unlock()
	data, err := json.Marshal(map[string]any{"wake_id": "wke_00000000000000000000000000", "type": "mailbox.wake", "member_id": memberID, "session_id": sessionID, "kind": kind,
		"reason": "admission", "unread_total": 1, "unread_priority": 0, "unread_notices": 0,
		"senders": []map[string]any{{"member_id": "mem_sender", "label": sender}}, "priority_ids": []string{}, "more": false})
	if err != nil {
		t.Fatal(err)
	}
	fixture.wakes <- string(data)
}

func (fixture *roomFixture) bootstrapCount() int {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return fixture.bootstraps
}

func (fixture *roomFixture) statusCount() int {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return len(fixture.statuses)
}

// lastStatus is the latest agent-status body the room published.
func (fixture *roomFixture) lastStatus(t *testing.T) map[string]any {
	t.Helper()
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.statuses) == 0 {
		t.Fatal("no agent status was published")
	}
	var value map[string]any
	if err := json.Unmarshal(fixture.statuses[len(fixture.statuses)-1], &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func roomFenced(room *copilotRoom) bool {
	select {
	case <-room.Fenced():
		return true
	default:
		return false
	}
}

// recorder is an http.RoundTripper over a handler function, for fakes that
// are easier to write as handlers.
type recorder func(http.ResponseWriter, *http.Request)

func (handler recorder) RoundTrip(request *http.Request) (*http.Response, error) {
	response := httptest.NewRecorder()
	handler(response, request)
	return response.Result(), nil
}

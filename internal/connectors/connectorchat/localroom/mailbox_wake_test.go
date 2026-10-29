package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/settings"
)

func mailboxWakeRoom() *Room {
	room := testRoom(&http.Client{})
	room.ctx = context.Background()
	room.session.id = "ses_logical"
	return room
}

func mailboxWakeEvent(t *testing.T, room *Room, kind string, count int64) serverEvent {
	t.Helper()
	wake := connectorchat.MailboxWake{
		WakeID: "wke_00000000000000000000000000", Type: "mailbox.wake", MemberID: room.Attachment().MemberID,
		SessionID: room.currentSession().id, Kind: kind, Reason: "admission",
		MailboxSummary: connectorchat.MailboxSummary{UnreadTotal: count},
	}
	encoded, err := json.Marshal(wake)
	if err != nil {
		t.Fatal(err)
	}
	return serverEvent{kind: "mailbox.wake", data: string(encoded)}
}

func receiveMailboxWake(t *testing.T, room *Room) connectorchat.MailboxWake {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wake, err := room.NextMailboxWake(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return wake
}

func replaceMailboxSession(t *testing.T, room *Room) {
	t.Helper()
	response := connectorchat.BootstrapResponse{RoomInstructions: roomPolicyFixture(1, "base policy"), SessionHandle: "handle_replacement"}
	response.Session.ID = "ses_replacement"
	attachment := room.Attachment()
	response.Member.ID, response.Member.AuthorityEpoch = attachment.MemberID, attachment.AuthorityEpoch
	room.retireGeneration()
	if err := room.commitSession(&http.Client{}, response, connectorchat.ContextSnapshot{RoomInstructions: roomPolicyFixture(1, "base policy")}, room.currentSession()); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	room.connected = true
	room.connectionState = connectionConnected
	room.eventsConnected = true
	room.eventsGeneration = room.session.generation
	room.mu.Unlock()
}

func TestMailboxWakesCoalesceSeparatelyBeforePushAdmission(t *testing.T) {
	room := mailboxWakeRoom()
	for _, item := range []struct {
		kind  string
		count int64
	}{{"normal", 1}, {"priority", 2}, {"priority", 3}, {"normal", 4}} {
		if err := room.observeEvent(context.Background(), room.currentSession(), mailboxWakeEvent(t, room, item.kind, item.count)); err != nil {
			t.Fatal(err)
		}
	}
	// Nothing consumes before the adapter admits its push worker. There are
	// two hints, not a queue proportional to the number of arrivals.
	room.mu.RLock()
	bufferedBoth := room.normalWake != nil && room.priorityWake != nil
	room.mu.RUnlock()
	if !bufferedBoth {
		t.Fatal("normal and priority hints did not survive delayed push admission")
	}
	for _, want := range []struct {
		kind  string
		count int64
	}{{"priority", 3}, {"normal", 4}} {
		wake := receiveMailboxWake(t, room)
		if wake.Kind != want.kind || wake.UnreadTotal != want.count || wake.Generation != 1 {
			t.Fatalf("wake = %+v, want kind=%s count=%d generation=1", wake, want.kind, want.count)
		}
		encoded, _ := json.Marshal(wake)
		if strings.Contains(string(encoded), "Generation") || strings.Contains(string(encoded), "generation") {
			t.Fatalf("local generation leaked into server frame: %s", encoded)
		}
	}
	room.mu.RLock()
	defer room.mu.RUnlock()
	if room.normalWake != nil || room.priorityWake != nil {
		t.Fatal("consuming hints did not empty both bounded slots")
	}
}

func TestMailboxWakeMatchesMemberSessionAndGenerationWithoutMovingCursor(t *testing.T) {
	for _, wrong := range []string{"member", "session", "source_session", "generation", "fenced"} {
		t.Run(wrong, func(t *testing.T) {
			room := mailboxWakeRoom()
			source := room.currentSession()
			event := mailboxWakeEvent(t, room, "normal", 1)
			switch wrong {
			case "member":
				event.data = strings.ReplaceAll(event.data, "mem_test", "mem_other")
			case "session":
				event.data = strings.ReplaceAll(event.data, "ses_logical", "ses_other")
			case "source_session":
				source.id = "ses_other"
			case "generation":
				source.generation++
			case "fenced":
				room.Fence()
			}
			// Check the locked receiver too: replacement can occur after the
			// event loop's preliminary generation check.
			if err := room.observeMailboxWake(source, event.data); err != nil {
				t.Fatal(err)
			}
			room.mu.RLock()
			defer room.mu.RUnlock()
			if room.normalWake != nil || room.priorityWake != nil {
				t.Fatal("retired or foreign wake was buffered")
			}
		})
	}
	room := mailboxWakeRoom()
	room.eventCursor = 7
	event := mailboxWakeEvent(t, room, "normal", 1)
	event.id = "99" // Live hints must not acknowledge durable events, even if mislabelled with an ID.
	if err := room.observeEvent(context.Background(), room.currentSession(), event); err != nil {
		t.Fatal(err)
	}
	_ = receiveMailboxWake(t, room)
	if room.eventCursor != 7 {
		t.Fatalf("wake advanced durable cursor to %d", room.eventCursor)
	}
}

func TestMailboxWakeInvalidFrameFailsVisibly(t *testing.T) {
	for _, data := range []string{`{`, `{}`, `{"type":"mailbox.wake","member_id":"mem_test","session_id":"ses_logical","kind":"other"}`} {
		room := mailboxWakeRoom()
		if err := room.observeMailboxWake(room.currentSession(), data); err == nil {
			t.Fatalf("invalid frame accepted: %s", data)
		}
	}
	room := mailboxWakeRoom()
	event := mailboxWakeEvent(t, room, "normal", 1)
	room.session.id = ""
	if err := room.observeMailboxWake(room.currentSession(), event.data); err == nil || !strings.Contains(err.Error(), "session ID") {
		t.Fatalf("missing bootstrap identity error = %v", err)
	}
}

func TestMailboxSessionReplacementRetiresBufferedAndAlreadyTakenWakes(t *testing.T) {
	room := mailboxWakeRoom()
	old := room.currentSession()
	oldEvent := mailboxWakeEvent(t, room, "normal", 1)
	if err := room.observeMailboxWake(old, oldEvent.data); err != nil {
		t.Fatal(err)
	}
	taken := receiveMailboxWake(t, room)
	for _, kind := range []string{"normal", "priority"} {
		if err := room.observeMailboxWake(old, mailboxWakeEvent(t, room, kind, 2).data); err != nil {
			t.Fatal(err)
		}
	}
	replaceMailboxSession(t, room)
	if room.IsCurrentSession(taken.Generation) {
		t.Fatal("already taken hint remained eligible after replacement")
	}
	room.mu.RLock()
	retained := room.normalWake != nil || room.priorityWake != nil
	room.mu.RUnlock()
	if retained {
		t.Fatal("replacement kept a retired pending hint")
	}
	if err := room.observeMailboxWake(old, oldEvent.data); err != nil {
		t.Fatal(err)
	}
	if err := room.observeMailboxWake(room.currentSession(), mailboxWakeEvent(t, room, "normal", 3).data); err != nil {
		t.Fatal(err)
	}
	wake := receiveMailboxWake(t, room)
	if wake.Generation != 2 || wake.SessionID != "ses_replacement" || wake.UnreadTotal != 3 {
		t.Fatalf("wake after replacement = %+v", wake)
	}
}

func TestMailboxWakeDelayedWorkerConsumesOnlyTheReplacementSession(t *testing.T) {
	room := mailboxWakeRoom()
	room.ctx, room.cancel = context.WithCancel(context.Background())
	// No cleanup I/O is needed in this worker-admission fixture.
	room.session.client = nil
	if err := room.observeMailboxWake(room.currentSession(), mailboxWakeEvent(t, room, "priority", 1).data); err != nil {
		t.Fatal(err)
	}
	admitted, release := make(chan struct{}), make(chan struct{})
	result := make(chan connectorchat.MailboxWake, 1)
	if err := room.StartWorker(func(ctx context.Context) {
		close(admitted)
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		wake, err := room.NextMailboxWake(ctx)
		if err == nil && room.IsCurrentSession(wake.Generation) {
			result <- wake
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	roomtest.Await(t, admitted, "delayed push worker")
	replaceMailboxSession(t, room)
	room.session.client = nil
	if err := room.observeMailboxWake(room.currentSession(), mailboxWakeEvent(t, room, "normal", 2).data); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case wake := <-result:
		if wake.Generation != 2 || wake.Kind != "normal" || wake.UnreadTotal != 2 {
			t.Fatalf("delayed native submission received retired hint: %+v", wake)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("delayed worker did not receive replacement wake")
	}
}

func TestMailboxWakeWaitEndsOnCallerLifetimeFenceAndClose(t *testing.T) {
	for _, ending := range []string{"caller", "lifetime", "fence", "close"} {
		t.Run(ending, func(t *testing.T) {
			room := mailboxWakeRoom()
			room.session.client = nil
			room.ctx, room.cancel = context.WithCancel(context.Background())
			defer room.cancel()
			caller, cancelCaller := context.WithCancel(context.Background())
			defer cancelCaller()
			started := make(chan struct{})
			result := make(chan error, 1)
			if err := room.StartWorker(func(context.Context) {
				close(started)
				_, err := room.NextMailboxWake(caller)
				result <- err
			}); err != nil {
				t.Fatal(err)
			}
			roomtest.Await(t, started, "mailbox waiter")
			switch ending {
			case "caller":
				cancelCaller()
			case "lifetime":
				room.cancel()
			case "fence":
				room.Fence()
			case "close":
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := room.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) && !errors.Is(err, errClosed) {
					t.Fatalf("waiter error = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("waiter outlived cancellation or fence")
			}
			room.group.Wait()
		})
	}
	room := mailboxWakeRoom()
	if err := room.observeMailboxWake(room.currentSession(), mailboxWakeEvent(t, room, "priority", 1).data); err != nil {
		t.Fatal(err)
	}
	room.Fence()
	room.mu.RLock()
	defer room.mu.RUnlock()
	if room.normalWake != nil || room.priorityWake != nil {
		t.Fatal("fence retained pending hints")
	}
}

func TestMailboxWakeArrivesOnTheExistingPassiveUnixEventStream(t *testing.T) {
	const logicalID = "ses_00000000000000000000000002"
	policyReady := make(chan struct{})
	var policyJSON string
	snapshot, _ := settings.NewSnapshot(settings.Defaults())
	snapshotJSON, _ := json.Marshal(snapshot)
	endpoint := roomtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-policyReady
		if r.Method != http.MethodDelete && r.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
			t.Errorf("background request was not passive: %s %s", r.Method, r.URL)
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/sessions/agent":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"room_instructions":`+policyJSON+`,"settings":`+string(snapshotJSON)+`,"session_handle":"handle_not_the_session_id","session":{"id":%q},"member":{"id":%q,"authority_epoch":1}}`, logicalID, dormantMember)
		case "GET /v1/snapshot":
			fmt.Fprint(w, `{"room_instructions":`+policyJSON+`,"through_sequence":7}`)
		case "PUT /v1/session/agent-status", "DELETE /v1/session":
			w.WriteHeader(http.StatusNoContent)
		case "GET /v1/events":
			if r.Header.Get("Authorization") != "TeamupSession handle_not_the_session_id" || r.URL.Query().Get("after_sequence") != "7" {
				t.Errorf("event request lost handle/cursor: %v %s", r.Header, r.URL)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "id: 7\nevent: live.snapshot\ndata: {\"members\":[],\"runtime\":{\"state\":\"ready\",\"idle_grace_active\":false},\"cursor_reset\":true,\"cursor\":7}\n\n")
			fmt.Fprintf(w, "event: mailbox.wake\ndata: {\"wake_id\":\"wke_00000000000000000000000000\",\"type\":\"mailbox.wake\",\"member_id\":%q,\"session_id\":%q,\"kind\":\"priority\",\"reason\":\"reset\",\"unread_total\":2,\"unread_priority\":1,\"unread_notices\":1,\"senders\":[{\"member_id\":\"mem_sender\",\"label\":\"Sender\"}],\"priority_ids\":[%q],\"more\":true}\n\n", dormantMember, logicalID, mailboxMessageID)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			t.Errorf("wake consumption made an unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	policyJSON = strings.Replace(roomPolicyFixtureJSON, roomPolicyFixtureID, endpoint.ProjectID, 1)
	close(policyReady)
	t.Chdir(endpoint.ProjectRoot)
	options := testOptions()
	options.ProjectRoot, options.ExpectedRoomID = "", endpoint.ProjectID
	room, err := NewWithSetup(context.Background(), connectorchat.Passive(context.Background()), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	wake := receiveMailboxWake(t, room)
	if wake.ProjectRoot != endpoint.ProjectRoot || wake.Generation != 1 || wake.SessionID != logicalID || wake.Kind != "priority" || wake.Reason != "reset" ||
		wake.UnreadTotal != 2 || wake.UnreadPriority != 1 || wake.UnreadNotices != 1 || !wake.More ||
		len(wake.Senders) != 1 || wake.Senders[0].Label != "Sender" || len(wake.PriorityIDs) != 1 || wake.PriorityIDs[0] != mailboxMessageID {
		t.Fatalf("Unix event frame = %+v", wake)
	}
	room.mu.RLock()
	defer room.mu.RUnlock()
	if room.eventCursor != 7 {
		t.Fatalf("live Unix wake advanced durable cursor: %d", room.eventCursor)
	}
}

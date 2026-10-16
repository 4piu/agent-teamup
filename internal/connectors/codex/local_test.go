package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

const codexFixtureMember = "mem_00000000000000000000000004"

func newCodexWire() *roomtest.Wire {
	wire := roomtest.NewWire()
	wire.Set("room", "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201,
		Body: `{"session_handle":"ses_new","session":{"id":"ses_fixture"},"member":{"id":"` + codexFixtureMember + `","authority_epoch":1}}`})
	return wire
}

func codexStreamWakeReply() roomtest.Reply {
	return roomtest.Reply{Status: http.StatusOK,
		Body: `event: mailbox.wake` + "\n" + `data: {"type":"mailbox.wake","member_id":"` + codexFixtureMember + `","session_id":"ses_fixture","kind":"normal","reason":"reset","unread_total":1,"unread_priority":0,"unread_notices":0,"senders":[],"priority_ids":[],"more":false}` + "\n\n"}
}

func awaitCodexInitialStream(t *testing.T, room *localRoom) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := room.NextMailboxWake(ctx); err != nil {
		t.Fatal(err)
	}
}

func testSharedCodexRoom(t *testing.T, wire *roomtest.Wire, driver ManagedDriver) *localRoom {
	t.Helper()
	server := codexPolicyWireServer(t, wire)
	room, err := newCodexRoom(context.Background(), connectorchat.Passive(context.Background()), "true", driver, localroom.Options{
		Profile: codexBYOCProfile(), Subject: testThreadID,
		ProjectRoot: server.ProjectRoot, ExpectedRoomID: server.ProjectID,
		DormantProbeInterval: 5 * time.Millisecond,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		wire.ReleaseAll()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := room.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return room
}

func waitCodex(t *testing.T, condition func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCodexSharedRoomPreservesInstructionsAndDeferredPush(t *testing.T) {
	wire := newCodexWire()
	wire.Set("room", "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201,
		Body: `{"session_handle":"ses_new","member":{"id":"` + codexFixtureMember + `","authority_epoch":4},"channel_ids":["chn_global"],"instructions":[{"channel_id":"chn_global","revision":2,"text":"exact context"}]}`})
	room := testSharedCodexRoom(t, wire, nil)
	if room.pushStarted {
		t.Fatal("preparation admitted native work before promotion")
	}
	if room.SessionGeneration() != 1 || room.Attachment().AuthorityEpoch != 4 || len(room.Attachment().Instructions) != 1 {
		t.Fatalf("shared attachment = %+v", room.Attachment())
	}
	if wire.Count("room", "GET", "/v1/deliveries") != 0 {
		t.Fatal("native pump ran during preparation")
	}
	if initial := room.TakeInstructionUpdates(); len(initial) != 1 || initial[0].Text != "exact context" {
		t.Fatalf("initial instructions = %+v", initial)
	}
	if repeated := room.TakeInstructionUpdates(); len(repeated) != 0 {
		t.Fatal("initial instructions repeated")
	}
	if err := room.startPush(); err != nil {
		t.Fatal(err)
	}
	waitCodex(t, func() bool { return wire.Count("room", "PUT", "/v1/session/agent-status") > 1 }, "push observer did not start")
	// Admission is idempotent in the adapter, without another session or pump.
	if err := room.startPush(); err != nil {
		t.Fatal(err)
	}
	if wire.Count("room", "POST", "/v1/sessions/agent") != 1 {
		t.Fatal("push start rebuilt the session")
	}
}

// The old delivery-done assertion raced cleanup: the fence cancels native work
// before DELETE completes. Keep the real pump regression on the composed room.
func TestCodexDeliveryWorkerStopsOnTerminalReattach(t *testing.T) {
	wire := newCodexWire()
	wire.Set("room", "GET", "/v1/events", codexStreamWakeReply())
	room := testSharedCodexRoom(t, wire, nil)
	awaitCodexInitialStream(t, room)
	room.lastStatusRefresh = time.Now()
	wire.Set("room", "GET", "/v1/snapshot", roomtest.Unauthorized())
	wire.Set("room", "POST", "/v1/sessions/agent", roomtest.Refusal("member_dismissed"))
	cleanup := wire.Gate()
	wire.Set("room", "DELETE", "/v1/session", roomtest.Reply{Status: http.StatusNoContent, Gate: cleanup})
	done := make(chan struct{})
	if err := room.Room.StartWorker(func(ctx context.Context) { defer close(done); room.wakes(ctx) }); err != nil {
		t.Fatal(err)
	}
	_, _ = room.Snapshot(connectorchat.Passive(context.Background()))
	roomtest.Await(t, cleanup.Entered, "terminal cleanup started")
	roomtest.Await(t, done, "terminal delivery worker")
	cleanup.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := room.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(room.TerminalCause(), localroom.ErrMemberDismissed) || room.isConnected() {
		t.Fatal("delivery worker did not fence its attachment")
	}
	if wire.Count("room", "POST", "/v1/sessions/agent") != 2 || wire.Count("room", "DELETE", "/v1/session") != 1 {
		t.Fatal("delivery worker retried or missed cleanup")
	}
}

func TestPreparedCodexRoomLatePromotionCannotStartPush(t *testing.T) {
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := room.startPush(); err == nil {
		t.Fatal("late promotion admitted a native pump")
	}
	if wire.Count("room", "GET", "/v1/deliveries") != 0 {
		t.Fatal("late promotion polled native input")
	}
}

func TestPreparedCodexConstructorOutlivesSetupAndWaitsForPromotion(t *testing.T) {
	wire := newCodexWire()
	server := codexPolicyWireServer(t, wire)
	t.Chdir(server.ProjectRoot)
	setup, cancel := context.WithCancel(connectorchat.Passive(context.Background()))
	defer cancel()
	prepared, err := newPreparedRoom(setup, context.Background(), testThreadID, "true", server.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	room := prepared.(*localRoom)
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	if room.pushStarted {
		t.Fatal("prepared constructor admitted native work before promotion")
	}
	cancel()
	if _, err := room.Snapshot(context.Background()); err != nil {
		t.Fatalf("prepared room died with setup: %v", err)
	}
	if wire.Count("room", "GET", "/v1/deliveries") != 0 {
		t.Fatal("prepared constructor started native delivery")
	}
	if err := room.startPush(); err != nil {
		t.Fatal(err)
	}
	waitCodex(t, func() bool { return wire.Count("room", "PUT", "/v1/session/agent-status") > 1 }, "promotion did not start push observer")
}

func TestCodexNativeStatusRetainsEvidenceTimeAndSupport(t *testing.T) {
	wire := newCodexWire()
	observed := time.Date(2020, 1, 2, 3, 4, 5, 6, time.UTC)
	driver := fakeManagedDriver{response: ManagedDriverResponse{
		NativeThreadID: testThreadID, Outcome: "succeeded", Status: "idle", ObservedAt: observed.Format(time.RFC3339Nano),
	}}
	room := testSharedCodexRoom(t, wire, driver)
	room.refreshNativeActivity(context.Background())
	var status struct {
		Status     string                      `json:"status"`
		ObservedAt time.Time                   `json:"observed_at"`
		Support    connectorchat.NativeSupport `json:"native_support"`
	}
	for _, request := range wire.Requests() {
		if request.Path == "/v1/session/agent-status" {
			if request.Intent != connectorchat.IntentPassive {
				t.Fatal("native status counted as a use")
			}
			if err := json.Unmarshal([]byte(request.Body), &status); err != nil {
				t.Fatal(err)
			}
		}
	}
	if status.Status != "idle" || !status.ObservedAt.Equal(observed) || !status.Support.Start || !status.Support.Steer || status.Support.Queue || status.Support.Interrupt {
		t.Fatalf("native observation was changed: %+v", status)
	}
}

// TestCodexInputTransportKeepsItsOriginAcrossReattach retired with input
// transport: Codex no longer starts or finishes delivery inputs. Wake tests
// instead pin that a retired generation cannot enter the native boundary.

func TestCodexBackgroundReattachUsesSharedPinAndPassiveIntent(t *testing.T) {
	wire := newCodexWire()
	// Receiving this frame proves the initial stream has completed its
	// connected transition before the passive request loses authorization.
	wire.Set("room", "GET", "/v1/events", codexStreamWakeReply())
	room := testSharedCodexRoom(t, wire, nil)
	awaitCodexInitialStream(t, room)
	wire.Set("room", "GET", "/v1/members/"+codexFixtureMember+"/inbox/summary", roomtest.Unauthorized())
	if _, err := room.MailboxSummary(connectorchat.Passive(context.Background())); err == nil {
		t.Fatal("background authorization loss was ignored")
	}
	waitCodex(t, func() bool { return room.SessionGeneration() == 2 }, "passive reattach did not commit")
	if !room.isConnected() || room.Attachment().MemberID != codexFixtureMember || room.Attachment().AuthorityEpoch != 1 {
		t.Fatalf("reattachment = %+v", room.Attachment())
	}
	bootstraps := 0
	for _, request := range wire.Requests() {
		if request.Path == "/v1/sessions/agent" {
			bootstraps++
			if bootstraps > 1 && (request.Intent != connectorchat.IntentPassive || !strings.Contains(request.Body, `"pinned_member"`)) {
				t.Fatalf("background reattach lost intent or pin: %+v", request)
			}
		}
	}
}

// These older channel/session fixtures use an explicitly uninitialized current
// policy for this test-owned room. Policy tests supply their own exact record.
func codexPolicyWireServer(t *testing.T, wire *roomtest.Wire) *roomtest.Server {
	t.Helper()
	client := wire.Client("room")
	var server *roomtest.Server
	server = roomtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, err := client.Transport.RoundTrip(r)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		defer response.Body.Close()
		if response.StatusCode >= 200 && response.StatusCode < 300 && (r.URL.Path == "/v1/snapshot" || r.URL.Path == "/v1/sessions/agent") {
			var body map[string]any
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			if _, exists := body["room_instructions"]; !exists {
				body["room_instructions"] = connectorchat.RoomInstructions{RoomID: server.ProjectID}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(response.StatusCode)
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		// Preserve the existing stream transport behavior, including cancellation.
		if r.URL.Path == "/v1/events" && response.StatusCode == 200 {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			_, _ = io.Copy(w, response.Body)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}))
	t.Cleanup(wire.ReleaseAll)
	return server
}

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

const codexEmptyRoomPolicyJSON = `{"room_id":"prj_00000000000000000000000000","text":"","revision":0,"author_role":null,"author_member_id":null,"updated_at":null}`

const codexFixtureMember = "mem_00000000000000000000000004"

func newCodexWire() *roomtest.Wire {
	wire := roomtest.NewWire()
	wire.Set("room", "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201,
		Body: `{"room_instructions":` + codexEmptyRoomPolicyJSON + `,"session_handle":"ses_new","session":{"id":"ses_fixture"},"member":{"id":"` + codexFixtureMember + `","authority_epoch":1}}`})
	wire.Set("room", "POST", "/v1/session/wake-reports", roomtest.Reply{Status: 200, Body: `{"state":"recorded"}`})
	return wire
}

func codexStreamWakeReply() roomtest.Reply {
	return roomtest.Reply{Status: http.StatusOK,
		Body: `event: mailbox.wake` + "\n" + `data: {"wake_id":"wke_00000000000000000000000000","type":"mailbox.wake","member_id":"` + codexFixtureMember + `","session_id":"ses_fixture","kind":"normal","reason":"reset","unread_total":1,"unread_priority":0,"unread_notices":0,"senders":[],"priority_ids":[],"more":false}` + "\n\n"}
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
	server := roomtest.NewWireServer(t, wire, "room")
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
		Body: `{"room_instructions":` + codexEmptyRoomPolicyJSON + `,"session_handle":"ses_new","member":{"id":"` + codexFixtureMember + `","authority_epoch":4},"channel_ids":["chn_global"],"instructions":[{"channel_id":"chn_global","revision":2,"text":"exact context"}]}`})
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
	wire.Set("room", "DELETE", "/v1/session", roomtest.Reply{Status: http.StatusNoContent})
	done := make(chan struct{})
	if err := room.Room.StartWorker(func(ctx context.Context) { defer close(done); room.wakes(ctx) }); err != nil {
		t.Fatal(err)
	}
	_, _ = room.Snapshot(connectorchat.Passive(context.Background()))
	roomtest.Await(t, done, "terminal delivery worker")
	if wire.Count("room", "DELETE", "/v1/session") != 0 {
		t.Fatal("terminal reattach deleted its retired session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := room.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(room.TerminalCause(), localroom.ErrMemberDismissed) || room.isConnected() {
		t.Fatal("delivery worker did not fence its attachment")
	}
	if wire.Count("room", "POST", "/v1/sessions/agent") != 2 || wire.Count("room", "DELETE", "/v1/session") != 0 {
		t.Fatal("delivery worker retried or Close deleted a retired session")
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
	server := roomtest.NewWireServer(t, wire, "room")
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
	waitCodex(t, func() bool { return room.SessionGeneration() == 2 && room.isConnected() }, "passive reattach did not reopen its event stream")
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

package codex

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

const codexEmptyRoomPolicyJSON = `{"room_id":"prj_00000000000000000000000000","text":"","revision":0,"author_role":null,"author_member_id":null,"updated_at":null}`

const testTurnID = "223e4567-e89b-12d3-a456-426614174000"

const codexFixtureMember = "mem_00000000000000000000000004"

func newCodexWire() *roomtest.Wire {
	wire := roomtest.NewWire()
	wire.Set("room", "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201,
		Body: `{"room_instructions":` + codexEmptyRoomPolicyJSON + `,"session_handle":"ses_new","session":{"id":"ses_fixture"},"member":{"id":"` + codexFixtureMember + `","authority_epoch":1}}`})
	return wire
}

func awaitCodexInitialStream(t *testing.T, room *localRoom) {
	t.Helper()
	waitCodex(t, room.isConnected, "initial event stream did not connect")
}

func testSharedCodexRoom(t *testing.T, wire *roomtest.Wire) *localRoom {
	t.Helper()
	server := roomtest.NewWireServer(t, wire, "room")
	room, err := newCodexRoom(context.Background(), connectorchat.Passive(context.Background()), codexTestQueueProgram(), localroom.Options{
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
	room := testSharedCodexRoom(t, wire)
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
	room := testSharedCodexRoom(t, wire)
	awaitCodexInitialStream(t, room)
	wire.Set("room", "GET", "/v1/snapshot", roomtest.Unauthorized())
	wire.Set("room", "POST", "/v1/sessions/agent", roomtest.Refusal("member_dismissed"))
	wire.Set("room", "DELETE", "/v1/session", roomtest.Reply{Status: http.StatusNoContent})
	done := make(chan struct{})
	if err := room.Room.StartWorker(func(ctx context.Context) { defer close(done); room.observeOwnSession(ctx) }); err != nil {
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
	room := testSharedCodexRoom(t, wire)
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
	prepared, err := newPreparedRoom(setup, context.Background(), testThreadID, codexTestQueueProgram(), server.ProjectID)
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

func TestCodexBackgroundReattachUsesSharedPinAndPassiveIntent(t *testing.T) {
	wire := newCodexWire()
	// Wait for the initial stream connected transition before losing authorization.
	room := testSharedCodexRoom(t, wire)
	awaitCodexInitialStream(t, room)
	wire.Set("room", "GET", "/v1/members/"+codexFixtureMember+"/inbox", roomtest.Unauthorized())
	if _, err := room.Mailbox(connectorchat.Passive(context.Background()), connectorchat.MailboxRequest{}); err == nil {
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

// These room fixtures check connector state without submitting a native turn.
func codexTestQueueProgram() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("SystemRoot"), "System32", "where.exe")
	}
	return "true"
}

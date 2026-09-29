package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type persistentFakeRoom struct {
	fakeRoom
	pending   []connectorchat.DeliveryDocument
	started   connectorchat.StartedDelivery
	finished  []connectorchat.DeliveryOutcome
	finishErr error
	statuses  []localroom.AgentStatus
}

func (*persistentFakeRoom) EnsureConnected(context.Context) error { return nil }
func (room *persistentFakeRoom) PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error) {
	return append([]connectorchat.DeliveryDocument(nil), room.pending...), nil
}
func (room *persistentFakeRoom) StartDelivery(context.Context, string, int64) (connectorchat.StartedDelivery, error) {
	return room.started, nil
}
func (room *persistentFakeRoom) FinishDelivery(_ context.Context, _ connectorchat.DeliveryDocument, outcome connectorchat.DeliveryOutcome) error {
	room.finished = append(room.finished, outcome)
	return room.finishErr
}
func (room *persistentFakeRoom) UpdateStatus(_ context.Context, status localroom.AgentStatus) error {
	room.statuses = append(room.statuses, status)
	return nil
}

func TestRunBridgeBindsExactPluginIdentityAndServesPersistentTools(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err = canonicalDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d}}`, testSessionID, root, os.Getppid())
	identityRequest := `{"version":1,"kind":"request","id":"req-identity","method":"bridge.identity","payload":{}}`
	statusRequest := `{"version":1,"kind":"request","id":"req-status","method":"chat.status","payload":{}}`
	goodbye := `{"version":1,"kind":"goodbye"}`
	input := strings.NewReader(hello + "\n" + identityRequest + "\n" + statusRequest + "\n" + goodbye + "\n")
	room := &persistentFakeRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{
		MemberID: "mem_open", NativeSubject: testSessionID, ChannelIDs: []string{"chn_global"},
	}}}
	var subject string
	var output bytes.Buffer
	err = runBridge(context.Background(), input, &output, func(_ context.Context, value, _ string) (persistentRoom, error) {
		subject = value
		return room, nil
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if subject != testSessionID || room.closed != 1 {
		t.Fatalf("subject=%q closed=%d", subject, room.closed)
	}
	decoder := newBridgeDecoder(&output)
	var ready, identityResponse, statusResponse bridgeFrame
	if err := decoder.decode(&ready); err != nil {
		t.Fatal(err)
	}
	if err := decoder.decode(&identityResponse); err != nil {
		t.Fatal(err)
	}
	if err := decoder.decode(&statusResponse); err != nil {
		t.Fatal(err)
	}
	if ready.Kind != "event" || ready.Method != "bridge.ready" || identityResponse.Kind != "response" || identityResponse.ID != "req-identity" ||
		statusResponse.Kind != "response" || statusResponse.ID != "req-status" {
		t.Fatalf("ready=%#v identity=%#v status=%#v", ready, identityResponse, statusResponse)
	}
	var identity map[string]any
	if err := json.Unmarshal(identityResponse.Payload, &identity); err != nil {
		t.Fatal(err)
	}
	if identity["member_id"] != "mem_open" || identity["native_subject"] != testSessionID {
		t.Fatalf("identity = %#v", identity)
	}
	var result map[string]any
	if err := json.Unmarshal(statusResponse.Payload, &result); err != nil {
		t.Fatal(err)
	}
	methods, ok := result["delivery_methods"].([]any)
	if !ok || len(methods) != 3 {
		t.Fatalf("status delivery methods = %#v", result["delivery_methods"])
	}
}

func TestRunBridgeRejectsWrongLauncher(t *testing.T) {
	root, err := canonicalDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d}}`, testSessionID, root, os.Getppid()+1)
	err = runBridge(context.Background(), strings.NewReader(hello+"\n"), io.Discard, func(context.Context, string, string) (persistentRoom, error) {
		t.Fatal("room factory called for invalid launcher")
		return nil, nil
	}, false)
	if err == nil || !strings.Contains(err.Error(), "launcher") {
		t.Fatalf("wrong launcher error = %v", err)
	}
}

func TestBridgeNativeDeliveryReceipts(t *testing.T) {
	interrupted := true
	notInterrupted := false
	for _, test := range []struct {
		name, method, nativeDelivery, operation, code string
		interrupted                                   *bool
	}{
		{"queue", QueueMethodID, "queue", "queue", "native_queue_admitted", nil},
		{"steer", SteerMethodID, "steer", "steer", "native_steer_delivered", nil},
		{"interrupt-and-steer", InterruptSteerMethodID, "steer", "interrupt_and_steer", "native_interrupt_steer_delivered", &interrupted},
		{"interrupt-idle-and-steer", InterruptSteerMethodID, "steer", "interrupt_and_steer", "native_interrupt_steer_delivered", &notInterrupted},
	} {
		t.Run(test.name, func(t *testing.T) {
			pending := connectorchat.DeliveryDocument{ID: "del_test_" + test.name, MethodID: test.method, ContractVersion: 1, Arguments: json.RawMessage(`{}`), State: "pending", Revision: 1}
			started := pending
			started.State, started.Revision = "executing", 2
			room := &persistentFakeRoom{
				fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_open", NativeSubject: testSessionID}},
				pending:  []connectorchat.DeliveryDocument{pending},
				started: connectorchat.StartedDelivery{Disposition: "execute", Delivery: started, Message: connectorchat.DeliveryMessage{
					ID: "msg_room", SenderMemberID: "mem_sender", ChannelID: "chn_global", Importance: "normal",
				}},
			}
			room.started.Message.Content.Format, room.started.Message.Content.Text = "text/plain", "do the next step"
			state := newBridgeState()
			claimed, err := state.claim(context.Background(), room)
			if err != nil {
				t.Fatal(err)
			}
			value := claimed["delivery"].(map[string]any)
			if value["delivery"] != test.nativeDelivery || value["operation"] != test.operation || value["native_message_id"] == "" {
				t.Fatalf("claim = %#v", value)
			}
			if err := state.beginEffect(value["generation"].(string), pending.ID); err != nil {
				t.Fatal(err)
			}
			err = state.finish(context.Background(), room, nativeFinishInput{
				Generation: value["generation"].(string), DeliveryID: pending.ID, Outcome: "succeeded",
				NativeMessageID: value["native_message_id"].(string), Delivery: test.nativeDelivery, Interrupted: test.interrupted,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(room.finished) != 1 || room.finished[0].State != "succeeded" || room.finished[0].Code != test.code ||
				room.finished[0].Result["delivery"] != test.nativeDelivery {
				t.Fatalf("outcomes = %#v", room.finished)
			}
			if test.interrupted != nil && room.finished[0].Result["interrupted"] != *test.interrupted {
				t.Fatalf("interrupt receipt = %#v", room.finished[0].Result)
			}
		})
	}
}

func TestBridgeDeliveryLossRespectsEffectFence(t *testing.T) {
	newActive := func(t *testing.T) (*bridgeState, *persistentFakeRoom, map[string]any) {
		t.Helper()
		pending := connectorchat.DeliveryDocument{ID: "del_loss", MethodID: QueueMethodID, ContractVersion: 1, Arguments: json.RawMessage(`{}`), State: "pending", Revision: 1}
		started := pending
		started.State, started.Revision = "executing", 2
		room := &persistentFakeRoom{
			fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_open"}}, pending: []connectorchat.DeliveryDocument{pending},
			started: connectorchat.StartedDelivery{Disposition: "execute", Delivery: started, Message: connectorchat.DeliveryMessage{ID: "msg_room", SenderMemberID: "mem_sender", ChannelID: "chn_global", Importance: "normal"}},
		}
		room.started.Message.Content.Format, room.started.Message.Content.Text = "text/plain", "work"
		state := newBridgeState()
		claim, err := state.claim(context.Background(), room)
		if err != nil {
			t.Fatal(err)
		}
		return state, room, claim["delivery"].(map[string]any)
	}

	state, room, _ := newActive(t)
	state.settle(room)
	if len(room.finished) != 1 || room.finished[0].State != "failed" {
		t.Fatalf("pre-effect settle = %#v", room.finished)
	}

	state, room, claim := newActive(t)
	if err := state.beginEffect(claim["generation"].(string), "del_loss"); err != nil {
		t.Fatal(err)
	}
	state.settle(room)
	if len(room.finished) != 1 || room.finished[0].State != "outcome_unknown" {
		t.Fatalf("post-effect settle = %#v", room.finished)
	}
}

func TestBridgeRejectsSuccessBeforeEffectAndMismatchedReceipt(t *testing.T) {
	state := newBridgeState()
	room := &persistentFakeRoom{}
	state.active = &claimedDelivery{Delivery: connectorchat.DeliveryDocument{ID: "del_test", MethodID: QueueMethodID, State: "executing", Revision: 2}, NativeMessageID: "msg_expected"}
	input := nativeFinishInput{Generation: state.generation, DeliveryID: "del_test", Outcome: "succeeded", NativeMessageID: "msg_expected", Delivery: "queue"}
	if err := state.finish(context.Background(), room, input); err == nil {
		t.Fatal("success before effect start accepted")
	}
	if err := state.beginEffect(state.generation, "del_test"); err != nil {
		t.Fatal(err)
	}
	input.NativeMessageID = "msg_wrong"
	if err := state.finish(context.Background(), room, input); err == nil {
		t.Fatal("mismatched native receipt accepted")
	}
}

func TestBridgeRequiresInterruptReceiptForCompositeSuccess(t *testing.T) {
	state := newBridgeState()
	room := &persistentFakeRoom{}
	state.active = &claimedDelivery{
		Delivery:        connectorchat.DeliveryDocument{ID: "del_interrupt", MethodID: InterruptSteerMethodID, State: "executing", Revision: 2},
		NativeMessageID: "msg_expected",
	}
	if err := state.beginEffect(state.generation, "del_interrupt"); err != nil {
		t.Fatal(err)
	}
	err := state.finish(context.Background(), room, nativeFinishInput{
		Generation: state.generation, DeliveryID: "del_interrupt", Outcome: "succeeded",
		NativeMessageID: "msg_expected", Delivery: "steer",
	})
	if err == nil {
		t.Fatal("composite success without exact interrupt receipt was accepted")
	}
}

func TestBridgeKeepsExactNativeSuccessAcrossTerminalWriteFailure(t *testing.T) {
	state := newBridgeState()
	room := &persistentFakeRoom{finishErr: errors.New("temporary Teamup write failure")}
	state.active = &claimedDelivery{
		Delivery:        connectorchat.DeliveryDocument{ID: "del_test", MethodID: QueueMethodID, State: "executing", Revision: 2},
		NativeMessageID: "msg_expected",
	}
	if err := state.beginEffect(state.generation, "del_test"); err != nil {
		t.Fatal(err)
	}
	success := nativeFinishInput{
		Generation: state.generation, DeliveryID: "del_test", Outcome: "succeeded",
		NativeMessageID: "msg_expected", Delivery: "queue",
	}
	if err := state.finish(context.Background(), room, success); err == nil {
		t.Fatal("terminal write failure was not returned")
	}
	if err := state.finish(context.Background(), room, nativeFinishInput{
		Generation: state.generation, DeliveryID: "del_test", Outcome: "outcome_unknown",
	}); err == nil {
		t.Fatal("contradictory terminal outcome replaced the exact native success")
	}
	room.finishErr = nil
	if err := state.finish(context.Background(), room, success); err != nil {
		t.Fatalf("retry exact terminal success: %v", err)
	}
	if len(room.finished) != 2 || room.finished[1].State != "succeeded" || room.finished[1].Code != "native_queue_admitted" {
		t.Fatalf("terminal attempts = %#v", room.finished)
	}
}

func TestBridgeDecoderRejectsTruncatedAndOversizedFrames(t *testing.T) {
	var frame bridgeFrame
	if err := newBridgeDecoder(strings.NewReader(`{"version":1}`)).decode(&frame); !errors.Is(err, errTruncatedFrame) {
		t.Fatalf("truncated frame = %v", err)
	}
	oversized := strings.Repeat("x", maximumFrameBytes+1) + "\n"
	if err := newBridgeDecoder(strings.NewReader(oversized)).decode(&frame); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("oversized frame = %v", err)
	}
}

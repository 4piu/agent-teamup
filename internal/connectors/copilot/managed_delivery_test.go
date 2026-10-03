package copilot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type managedPumpRoom struct{ attachment connectorchat.Attachment }

func (room *managedPumpRoom) Attachment() connectorchat.Attachment { return room.attachment }
func (room *managedPumpRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	return room.attachment
}
func (room *managedPumpRoom) Connected() bool { return true }
func (room *managedPumpRoom) Snapshot(context.Context) (map[string]any, error) {
	return nil, errors.New("unused")
}
func (room *managedPumpRoom) History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error) {
	return nil, errors.New("unused")
}
func (room *managedPumpRoom) Send(context.Context, connectorchat.SendRequest) (map[string]any, error) {
	return nil, errors.New("unused")
}
func (room *managedPumpRoom) Acknowledge(context.Context, int64) (map[string]any, error) {
	return nil, errors.New("unused")
}
func (room *managedPumpRoom) TakeInstructionUpdates() []connectorchat.Instruction { return nil }
func (room *managedPumpRoom) Close(context.Context) error                         { return nil }

type managedPumpStore struct {
	input      connectorchat.DeliveryInput
	messages   []connectorchat.InputMessage
	proof      connectorchat.FinishInputRequest
	status     localroom.AgentStatus
	finishes   int
	loseFinish bool
	starts     []connectorchat.StartInputRequest
}

func (store *managedPumpStore) PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error) {
	if store.proof.Outcome != "" {
		return nil, nil
	}
	return []connectorchat.DeliveryDocument{{ID: "del_1", Revision: 1, State: "pending", Priority: store.input.Priority}}, nil
}
func (store *managedPumpStore) InputTransport() connectorchat.InputTransport { return store }
func (store *managedPumpStore) SessionGeneration() uint64                    { return 1 }
func (store *managedPumpStore) UpdateStatus(_ context.Context, status localroom.AgentStatus) error {
	store.status = status
	return nil
}
func (store *managedPumpStore) StartInput(_ context.Context, _ string, start connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	store.starts = append(store.starts, start)
	if start.Kind == "live" && store.input.Kind == "backlog" {
		return connectorchat.StartedInput{}, managedStartRejection("input_not_ready")
	}
	return connectorchat.StartedInput{Input: &store.input}, nil
}

type managedStartRejection string

func (err managedStartRejection) Error() string        { return string(err) }
func (err managedStartRejection) APIErrorCode() string { return string(err) }
func (store *managedPumpStore) InputMessages(_ context.Context, id string, after int64, limit int) (connectorchat.InputMessagePage, error) {
	return connectorchat.InputMessagePage{InputID: id, Messages: store.messages}, nil
}
func (store *managedPumpStore) FinishInput(_ context.Context, _ string, proof connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	store.finishes++
	store.proof = proof
	if store.loseFinish {
		store.loseFinish = false
		return connectorchat.FinishedInput{}, errors.New("lost finish response")
	}
	result := store.input
	result.State = "finished"
	result.Receipt = &connectorchat.InputReceipt{Outcome: proof.Outcome, Boundary: proof.Boundary}
	return connectorchat.FinishedInput{Input: result}, nil
}
func newManagedPumpFixture(action, responseKind string) (*managedDeliveryPump, *managedPumpStore, *int) {
	input := connectorchat.DeliveryInput{ID: "inp_fixture", RecipientMemberID: "mem_worker", Kind: "backlog", Priority: "normal", State: "executing", Revision: 1, DeliveryCount: 2}
	messages := make([]connectorchat.InputMessage, 2)
	for i := range messages {
		message := connectorchat.DeliveryMessage{ID: "msg_" + string(rune('1'+i)), SenderMemberID: "mem_sender", ChannelID: "chn_global", RecipientIDs: []string{"mem_worker"}, Priority: "normal", CreatedAt: time.Date(2026, 10, 2, 12, i, 0, 0, time.UTC)}
		message.Content.Format, message.Content.Text = "text/plain", "Original full text "+string(rune('1'+i))
		messages[i] = connectorchat.InputMessage{Index: int64(i + 1), DeliveryID: "del_" + string(rune('1'+i)), Message: message}
	}
	store := &managedPumpStore{input: input, messages: messages}
	calls := new(int)
	stream := &managedStream{pending: map[uint64]chan managedFrame{}}
	method := ManagedMethod{MethodID: "fixture/native", NativeAction: action, ResponseKind: responseKind}
	stream.encode = func(frame managedFrame) error {
		*calls++
		if frame.InputID != "inp_fixture" || !strings.Contains(frame.Text, "Original full text 1") || !strings.Contains(frame.Text, "Original full text 2") || !strings.Contains(frame.Text, "Accepted at: 2026-10-02T12:01:00Z") {
			return errors.New("not one complete original input")
		}
		response := managedFrame{Kind: "delivery_response", ID: frame.ID, InputID: frame.InputID, Outcome: "succeeded"}
		if responseKind == "terminal_prompt" {
			response.StopReason = "end_turn"
		} else {
			response.Code = "native_message_queued"
		}
		go stream.resolve(response)
		return nil
	}
	pump := &managedDeliveryPump{room: &managedPumpRoom{attachment: connectorchat.Attachment{MemberID: "mem_worker"}}, store: store, stream: stream, methods: map[string]ManagedMethod{action: method}, displayName: "Fixture", activity: "idle"}
	return pump, store, calls
}

func TestManagedDeliveryPumpReportsOneFullAcceptedACPInput(t *testing.T) {
	pump, store, calls := newManagedPumpFixture("start", "terminal_prompt")
	if err := pump.executePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 || store.proof.Outcome != "succeeded" || store.proof.Boundary != "accepted" || store.proof.NativeCorrelation == nil || *store.proof.NativeCorrelation != "inp_fixture" {
		t.Fatalf("calls=%d proof=%+v", *calls, store.proof)
	}
	if len(store.starts) != 2 || store.starts[0].Kind != "live" || store.starts[1].Kind != "backlog" {
		t.Fatalf("deferred input did not capture the whole backlog: %+v", store.starts)
	}
}

func TestManagedNormalLiveInputDoesNotWaitForDeferredBacklog(t *testing.T) {
	pump, store, calls := newManagedPumpFixture("start", "terminal_prompt")
	store.input.Kind, store.input.DeliveryCount = "live", 1
	store.messages = store.messages[:1]
	pump.stream.encode = func(frame managedFrame) error {
		*calls++
		if frame.InputID != store.input.ID || !strings.Contains(frame.Text, "Original full text 1") {
			return errors.New("normal live input was not delivered intact")
		}
		go pump.stream.resolve(managedFrame{Kind: "delivery_response", ID: frame.ID, InputID: frame.InputID, Outcome: "succeeded", StopReason: "end_turn"})
		return nil
	}
	if err := pump.executePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 || len(store.starts) != 1 || store.starts[0].Kind != "live" || store.proof.Boundary != "accepted" {
		t.Fatalf("normal message was delayed until backlog: calls=%d starts=%+v proof=%+v", *calls, store.starts, store.proof)
	}
}
func TestManagedDeliveryPumpReportsQueuedNativeInput(t *testing.T) {
	pump, store, calls := newManagedPumpFixture("queue", "queued")
	if err := pump.executePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 || store.proof.Outcome != "succeeded" || store.proof.Boundary != "native_queue" {
		t.Fatalf("calls=%d proof=%+v", *calls, store.proof)
	}
}
func TestManagedPumpLostFinishReplaysProofNotNative(t *testing.T) {
	pump, store, calls := newManagedPumpFixture("start", "terminal_prompt")
	store.loseFinish = true
	if err := pump.executePending(context.Background()); err == nil {
		t.Fatal("lost reply incorrectly confirmed")
	}
	if err := pump.executePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 || store.finishes != 2 {
		t.Fatalf("native calls=%d report calls=%d", *calls, store.finishes)
	}
}
func TestManagedQueuedPriorityPreferenceDoesNotClaimSteering(t *testing.T) {
	pump, store, _ := newManagedPumpFixture("steer", "queued")
	pump.activity = "busy"
	store.input.Kind, store.input.Priority = "live", "priority"
	proof := pump.executeNative(context.Background(), store.input, store.messages)
	if proof.Boundary != "native_queue" || proof.PriorityResult == nil || proof.PriorityResult.Outcome != "not_applied" || proof.PriorityResult.Reason.Code != "native_priority_queued" {
		t.Fatalf("overclaimed queue preference: %+v", proof)
	}
}
func TestManagedOutcomeTreatsLostOrMalformedNativeReceiptAsUnknown(t *testing.T) {
	for _, test := range []struct {
		frame managedFrame
		err   error
	}{
		{err: errors.New("lost terminal reply")}, {frame: managedFrame{Outcome: "succeeded"}}, {frame: managedFrame{Outcome: "failed"}},
	} {
		proof := managedDriverOutcome(test.frame, test.err)
		if proof.Outcome != "outcome_unknown" || proof.Boundary != "unknown" {
			t.Fatalf("unknown effect became replayable: %+v", proof)
		}
	}
}
func TestManagedSupportDoesNotAdvertiseQueuePreferenceAsSteering(t *testing.T) {
	support, _, err := managedNativeMethods([]ManagedMethod{{MethodID: "fixture/followup", NativeAction: "queue", ResponseKind: "queued", DisplayLabel: "Followup", SuccessBoundary: "Queue accepted"}, {MethodID: "fixture/preference", NativeAction: "steer", ResponseKind: "queued", DisplayLabel: "Preference", SuccessBoundary: "Queue preference accepted"}})
	if err != nil || !support.Queue || support.Steer {
		t.Fatalf("support=%+v err=%v", support, err)
	}
}

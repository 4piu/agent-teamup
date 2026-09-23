package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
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
	pending  connectorchat.DeliveryDocument
	started  connectorchat.StartedDelivery
	outcome  connectorchat.DeliveryOutcome
	finished chan struct{}
}

func (store *managedPumpStore) PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error) {
	if store.outcome.State != "" {
		return nil, nil
	}
	return []connectorchat.DeliveryDocument{store.pending}, nil
}
func (store *managedPumpStore) StartDelivery(context.Context, string, int64) (connectorchat.StartedDelivery, error) {
	return store.started, nil
}
func (store *managedPumpStore) FinishDelivery(_ context.Context, _ connectorchat.DeliveryDocument, outcome connectorchat.DeliveryOutcome) error {
	store.outcome = outcome
	close(store.finished)
	return nil
}

func TestManagedDeliveryPumpReportsTerminalACPPrompt(t *testing.T) {
	pending := connectorchat.DeliveryDocument{ID: "del_00000000000000000000000000", MethodID: PromptMethodID, ContractVersion: 1, Arguments: json.RawMessage(`{}`), State: "pending", Revision: 1}
	started := connectorchat.StartedDelivery{Disposition: "execute", Delivery: pending}
	started.Delivery.State, started.Delivery.Revision = "executing", 2
	started.Message.ID, started.Message.SenderMemberID, started.Message.ChannelID, started.Message.Importance = "msg_fixture", "mem_sender", "chn_global", "normal"
	started.Message.Content.Format, started.Message.Content.Text = "text/plain", "Do the work."
	store := &managedPumpStore{pending: pending, started: started, finished: make(chan struct{})}
	stream := &managedStream{pending: make(map[uint64]chan managedFrame)}
	stream.encode = func(frame managedFrame) error {
		if frame.Kind != "delivery_request" || frame.Method != PromptMethodID || frame.DeliveryID != pending.ID || frame.Text == "" {
			return errors.New("invalid request")
		}
		go stream.resolve(managedFrame{Kind: "delivery_response", ID: frame.ID, DeliveryID: frame.DeliveryID, Outcome: "succeeded", StopReason: "end_turn"})
		return nil
	}
	pump := &managedDeliveryPump{
		room:  &managedPumpRoom{attachment: connectorchat.Attachment{MemberID: "mem_copilot"}},
		store: store, stream: stream, methods: map[string]ManagedMethod{PromptMethodID: {
			MethodID: PromptMethodID, ResponseKind: "terminal_prompt",
		}}, displayName: "Copilot",
	}
	if err := pump.executePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-store.finished:
	case <-time.After(time.Second):
		t.Fatal("delivery did not finish")
	}
	if store.outcome.State != "succeeded" || store.outcome.Code != "native_prompt_terminal" || store.outcome.Result["stop_reason"] != "end_turn" {
		t.Fatalf("outcome=%+v", store.outcome)
	}
}

func TestManagedDeliveryPumpReportsQueuedNativeMessage(t *testing.T) {
	const methodID = "pi/follow-up"
	pending := connectorchat.DeliveryDocument{ID: "del_00000000000000000000000000", MethodID: methodID, ContractVersion: 1, Arguments: json.RawMessage(`{}`), State: "pending", Revision: 1}
	started := connectorchat.StartedDelivery{Disposition: "execute", Delivery: pending}
	started.Delivery.State, started.Delivery.Revision = "executing", 2
	started.Message.ID, started.Message.SenderMemberID, started.Message.ChannelID, started.Message.Importance = "msg_fixture", "mem_sender", "chn_global", "normal"
	started.Message.Content.Format, started.Message.Content.Text = "text/plain", "Queue the work."
	store := &managedPumpStore{pending: pending, started: started, finished: make(chan struct{})}
	stream := &managedStream{pending: make(map[uint64]chan managedFrame)}
	stream.encode = func(frame managedFrame) error {
		if frame.Kind != "delivery_request" || frame.Method != methodID {
			return errors.New("invalid queued request")
		}
		go stream.resolve(managedFrame{Kind: "delivery_response", ID: frame.ID, DeliveryID: frame.DeliveryID, Outcome: "succeeded", Code: "native_message_queued"})
		return nil
	}
	method := ManagedMethod{MethodID: methodID, ResponseKind: "queued", SuccessBoundary: "Pi accepted the follow-up into its native queue."}
	pump := &managedDeliveryPump{
		room: &managedPumpRoom{attachment: connectorchat.Attachment{MemberID: "mem_pi"}}, store: store, stream: stream,
		methods: map[string]ManagedMethod{methodID: method}, displayName: "Pi",
	}
	if err := pump.executePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.outcome.State != "succeeded" || store.outcome.Code != "native_message_queued" || store.outcome.Result["method_id"] != methodID {
		t.Fatalf("outcome=%+v", store.outcome)
	}
}

func TestManagedDeliveryOutcomeTreatsLostResponseAsUnknown(t *testing.T) {
	outcome := managedDriverOutcome(managedFrame{}, context.DeadlineExceeded)
	if outcome.State != "outcome_unknown" || outcome.Code != "native_result_unknown" {
		t.Fatalf("outcome=%+v", outcome)
	}
}

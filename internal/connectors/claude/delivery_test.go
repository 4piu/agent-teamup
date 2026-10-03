package claude

import (
	"context"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeDeliveryStore struct {
	mu         sync.Mutex
	pending    []connectorchat.DeliveryDocument
	started    connectorchat.StartedInput
	messages   []connectorchat.InputMessage
	startCalls int
	finish     []connectorchat.FinishInputRequest
	finishDone chan struct{}
	dropStart  bool
	dropFinish bool
}

func (store *fakeDeliveryStore) PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return append([]connectorchat.DeliveryDocument(nil), store.pending...), nil
}
func (store *fakeDeliveryStore) InputTransport() connectorchat.InputTransport { return store }
func (store *fakeDeliveryStore) StartInput(ctx context.Context, key string, start connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.startCalls++
	store.pending = nil
	if store.dropStart {
		store.dropStart = false
		return connectorchat.StartedInput{}, errors.New("lost start reply")
	}
	return store.started, nil
}
func (store *fakeDeliveryStore) InputMessages(context.Context, string, int64, int) (connectorchat.InputMessagePage, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return connectorchat.InputMessagePage{InputID: store.started.Input.ID, Messages: store.messages}, nil
}
func (store *fakeDeliveryStore) FinishInput(ctx context.Context, id string, proof connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.finish = append(store.finish, proof)
	if store.finishDone != nil {
		select {
		case store.finishDone <- struct{}{}:
		default:
		}
	}
	if store.dropFinish {
		store.dropFinish = false
		return connectorchat.FinishedInput{}, errors.New("lost finish reply")
	}
	input := *store.started.Input
	input.State = "finished"
	input.Receipt = &connectorchat.InputReceipt{Outcome: proof.Outcome, Boundary: proof.Boundary}
	if proof.Outcome == "deferred" {
		store.pending = []connectorchat.DeliveryDocument{{ID: "del_00000000000000000000000000", Priority: "normal", State: "pending", Revision: 3}}
	}
	return connectorchat.FinishedInput{Input: input}, nil
}

type fakeNativeDriver struct {
	mu       sync.Mutex
	calls    int
	delivery string
	text     string
	response DriverResponse
	err      error
}

func (driver *fakeNativeDriver) Execute(_ context.Context, inputID, text string) (DriverResponse, error) {
	driver.mu.Lock()
	defer driver.mu.Unlock()
	driver.calls++
	driver.delivery, driver.text = inputID, text
	return driver.response, driver.err
}
func deliveryFixture() *fakeDeliveryStore {
	input := connectorchat.DeliveryInput{ID: testInputID, RecipientMemberID: "mem_claude", Kind: "backlog", Priority: "normal", State: "executing", Revision: 1, DeliveryCount: 1}
	message := connectorchat.DeliveryMessage{ID: "msg_test", SenderMemberID: "mem_sender", ChannelID: "chn_global", RecipientIDs: []string{"mem_claude"}, Priority: "normal", CreatedAt: time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)}
	message.Content.Format = "text/plain"
	message.Content.Text = "Do the work."
	return &fakeDeliveryStore{pending: []connectorchat.DeliveryDocument{{ID: "del_00000000000000000000000000", State: "pending", Priority: "normal", Revision: 1}}, started: connectorchat.StartedInput{Input: &input}, messages: []connectorchat.InputMessage{{Index: 1, DeliveryID: "del_00000000000000000000000000", Message: message}}}
}
func TestDeliveryPumpCommitsThenExecutesExactDriverRequest(t *testing.T) {
	store := deliveryFixture()
	command, _ := driverCommandUUID(testSessionID, testInputID)
	driver := &fakeNativeDriver{response: DriverResponse{Version: driverProtocolVersion, InputID: testInputID, CommandUUID: command, NativeSessionID: testSessionID, Outcome: "succeeded", ReceiptState: "queued"}}
	pump, err := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}, store, driver)
	if err != nil {
		t.Fatal(err)
	}
	if err = pump.ExecutePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if driver.calls != 1 || driver.delivery != testInputID || len(store.finish) != 1 || store.finish[0].Outcome != "succeeded" || store.finish[0].Boundary != "native_queue" || *store.finish[0].NativeCorrelation != command {
		t.Fatalf("driver=%+v finish=%+v", driver, store.finish)
	}
	for _, wanted := range []string{"[Teamup input " + testInputID, "[Teamup message msg_test]", "Do the work.", "Accepted at: 2026-10-02", "use Teamup tools"} {
		if !strings.Contains(driver.text, wanted) {
			t.Errorf("input omits %q", wanted)
		}
	}
}
func TestDeliveryPumpRejectsIncompleteOriginalSnapshotBeforeDriver(t *testing.T) {
	store := deliveryFixture()
	store.messages[0].Message.CreatedAt = time.Time{}
	driver := &fakeNativeDriver{}
	pump, _ := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude"}}, store, driver)
	if err := pump.ExecutePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if driver.calls != 0 || store.finish[0].Outcome != "failed" || store.finish[0].Reason.Code != "invalid_message" {
		t.Fatalf("driver=%+v finish=%+v", driver, store.finish)
	}
}

func TestPromptHookReceiptPreservesNativeRouteBoundary(t *testing.T) {
	for _, test := range []struct {
		name, route, boundary string
	}{
		{"session inbox", SessionMessageMethodID, "native_queue"},
		{"idle terminal", CompatibilityMethodID, "accepted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := deliveryFixture()
			driver := &fakeNativeDriver{response: DriverResponse{Version: driverProtocolVersion, InputID: testInputID, NativeSessionID: testSessionID, Outcome: "succeeded", ReceiptState: "user_prompt_submit"}}
			room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}
			var pump *DeliveryPump
			var err error
			if test.route == SessionMessageMethodID {
				pump, err = NewSessionMessageDeliveryPump(room, store, driver)
			} else {
				pump, err = NewCompatibilityDeliveryPump(room, store, driver)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = pump.ExecutePending(context.Background()); err != nil {
				t.Fatal(err)
			}
			if driver.calls != 1 || len(store.finish) != 1 || store.finish[0].Outcome != "succeeded" || store.finish[0].Boundary != test.boundary ||
				store.finish[0].NativeCorrelation == nil || *store.finish[0].NativeCorrelation != testInputID {
				t.Fatalf("route=%s calls=%d receipts=%+v", test.route, driver.calls, store.finish)
			}
		})
	}
}
func TestDeliveryPumpPreservesDriverFailureBoundary(t *testing.T) {
	for _, test := range []struct {
		name    string
		driver  *fakeNativeDriver
		outcome string
	}{
		{"pre-effect", &fakeNativeDriver{err: &DriverError{DefiniteNoEffect: true}}, "deferred"},
		{"post-effect", &fakeNativeDriver{err: &DriverError{OutcomeUnknown: true}}, "outcome_unknown"},
		{"untyped", &fakeNativeDriver{err: errors.New("lost")}, "outcome_unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := deliveryFixture()
			pump, _ := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}, store, test.driver)
			if err := pump.ExecutePending(context.Background()); err != nil {
				t.Fatal(err)
			}
			if store.finish[0].Outcome != test.outcome {
				t.Fatalf("proof=%+v", store.finish[0])
			}
		})
	}
}
func TestDeliveryPumpRecoversHTTPRepliesWithoutNativeRepeat(t *testing.T) {
	store := deliveryFixture()
	store.dropStart = true
	store.dropFinish = true
	command, _ := driverCommandUUID(testSessionID, testInputID)
	driver := &fakeNativeDriver{response: DriverResponse{Version: 1, InputID: testInputID, CommandUUID: command, NativeSessionID: testSessionID, Outcome: "succeeded", ReceiptState: "queued"}}
	pump, _ := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}, store, driver)
	for index := 0; index < 3; index++ {
		err := pump.ExecutePending(context.Background())
		if (index < 2) != (err != nil) {
			t.Fatalf("cut%d err=%v", index, err)
		}
	}
	if driver.calls != 1 || store.startCalls != 2 || len(store.finish) != 2 {
		t.Fatalf("calls=%d starts=%d reports=%d", driver.calls, store.startCalls, len(store.finish))
	}
}
func TestDeferredInputDoesNotRepeatOnHeartbeat(t *testing.T) {
	store := deliveryFixture()
	driver := &fakeNativeDriver{err: &DriverError{DefiniteNoEffect: true}}
	pump, _ := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}, store, driver)
	for index := 0; index < 5; index++ {
		if err := pump.ExecutePending(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if driver.calls != 1 {
		t.Fatalf("deferred repeated on same pending IDs: %d", driver.calls)
	}
	store.pending = append(store.pending, connectorchat.DeliveryDocument{ID: "del_new", Priority: "normal", State: "pending", Revision: 1})
	if err := pump.ExecutePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if driver.calls != 1 {
		t.Fatal("unrelated arrival retried an unsupported native route")
	}
}

func TestFreshPriorityUsesOnlyProvenClaudeNativeQueue(t *testing.T) {
	store := deliveryFixture()
	store.pending[0].Priority = "priority"
	store.started.Input.Kind = "live"
	store.started.Input.Priority = "priority"
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}, statuses: []localroom.AgentStatus{{Status: "busy"}}}
	command, _ := driverCommandUUID(testSessionID, testInputID)
	driver := &fakeNativeDriver{response: DriverResponse{Version: 1, InputID: testInputID, CommandUUID: command, NativeSessionID: testSessionID, Outcome: "succeeded", ReceiptState: "queued"}}
	pump, _ := NewDeliveryPump(room, store, driver)
	if err := pump.ExecutePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	proof := store.finish[0]
	if proof.Boundary != "native_queue" || proof.PriorityResult == nil || proof.PriorityResult.Action != "none" || proof.PriorityResult.Outcome != "not_attempted" {
		t.Fatalf("unsupported priority falsely claimed: %+v", proof)
	}
}
func TestWholeSnapshotIsOneNativeInput(t *testing.T) {
	store := deliveryFixture()
	store.started.Input.DeliveryCount = 5
	for index := 1; index < 5; index++ {
		item := store.messages[0]
		item.Index = int64(index + 1)
		item.DeliveryID = fmt.Sprintf("del_%d", index)
		item.Message.ID = fmt.Sprintf("msg_%d", index)
		item.Message.Content.Text = fmt.Sprintf("old original %d", index)
		if index == 2 {
			item.Message.Priority = "priority"
		}
		store.messages = append(store.messages, item)
	}
	command, _ := driverCommandUUID(testSessionID, testInputID)
	driver := &fakeNativeDriver{response: DriverResponse{Version: 1, InputID: testInputID, CommandUUID: command, NativeSessionID: testSessionID, Outcome: "succeeded", ReceiptState: "queued"}}
	pump, _ := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}, store, driver)
	if err := pump.ExecutePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if driver.calls != 1 || !strings.Contains(driver.text, "old original 4") || !strings.Contains(driver.text, "Priority: priority") {
		t.Fatalf("input prefix or split: calls=%d text=%s", driver.calls, driver.text)
	}
}
func contains(value, part string) bool { return strings.Contains(value, part) }

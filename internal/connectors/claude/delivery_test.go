package claude

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type fakeDeliveryStore struct {
	mu         sync.Mutex
	pending    []connectorchat.DeliveryDocument
	started    connectorchat.StartedDelivery
	startCalls int
	finish     []DeliveryOutcome
	finishDone chan struct{}
}

func (store *fakeDeliveryStore) PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return append([]connectorchat.DeliveryDocument(nil), store.pending...), nil
}

func (store *fakeDeliveryStore) StartDelivery(context.Context, string, int64) (connectorchat.StartedDelivery, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.startCalls++
	return store.started, nil
}

func (store *fakeDeliveryStore) FinishDelivery(_ context.Context, _ connectorchat.DeliveryDocument, outcome DeliveryOutcome) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.finish = append(store.finish, outcome)
	if store.finishDone != nil {
		select {
		case store.finishDone <- struct{}{}:
		default:
		}
	}
	return nil
}

type fakeNativeDriver struct {
	mu       sync.Mutex
	calls    int
	delivery string
	text     string
	response DriverResponse
	err      error
}

func (driver *fakeNativeDriver) Execute(_ context.Context, deliveryID, text string) (DriverResponse, error) {
	driver.mu.Lock()
	defer driver.mu.Unlock()
	driver.calls++
	driver.delivery, driver.text = deliveryID, text
	return driver.response, driver.err
}

func TestDeliveryPumpCommitsThenExecutesExactDriverRequest(t *testing.T) {
	store := deliveryFixture()
	driver := &fakeNativeDriver{response: DriverResponse{
		Version: driverProtocolVersion, DeliveryID: testDeliveryID,
		CommandUUID: "7373b325-44d4-5cb9-8782-2994f00144d7", NativeSessionID: testSessionID,
		Outcome: "succeeded", ReceiptState: "queued",
	}}
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}
	pump, err := NewDeliveryPump(room, store, driver)
	if err != nil {
		t.Fatal(err)
	}
	if err = pump.ExecutePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	driver.mu.Lock()
	calls, deliveryID, text := driver.calls, driver.delivery, driver.text
	driver.mu.Unlock()
	store.mu.Lock()
	finishes := append([]DeliveryOutcome(nil), store.finish...)
	store.mu.Unlock()
	if calls != 1 || deliveryID != testDeliveryID || len(finishes) != 1 || finishes[0].State != "succeeded" ||
		finishes[0].Result["queued_command_uuid"] != "7373b325-44d4-5cb9-8782-2994f00144d7" {
		t.Fatalf("calls=%d delivery=%q finishes=%+v", calls, deliveryID, finishes)
	}
	for _, wanted := range []string{"[Teamup message msg_test]", "Do the work.", "use Teamup tools"} {
		if !contains(text, wanted) {
			t.Errorf("driver text omits %q: %s", wanted, text)
		}
	}
}

func TestDeliveryPumpRejectsInvalidContractBeforeDriver(t *testing.T) {
	store := deliveryFixture()
	store.started.Delivery.MethodID = "other/method"
	driver := &fakeNativeDriver{}
	pump, err := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude"}}, store, driver)
	if err != nil {
		t.Fatal(err)
	}
	if err = pump.ExecutePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	driver.mu.Lock()
	calls := driver.calls
	driver.mu.Unlock()
	store.mu.Lock()
	outcome := store.finish[0]
	store.mu.Unlock()
	if calls != 0 || outcome.State != "failed" || outcome.Code != "invalid_delivery" {
		t.Fatalf("calls=%d outcome=%+v", calls, outcome)
	}
}

func TestDeliveryPumpPreservesDriverFailureBoundary(t *testing.T) {
	tests := []struct {
		name   string
		driver *fakeNativeDriver
		state  string
		code   string
	}{
		{name: "pre-effect", driver: &fakeNativeDriver{err: &DriverError{DefiniteNoEffect: true}}, state: "failed", code: "native_not_executed"},
		{name: "post-effect", driver: &fakeNativeDriver{err: &DriverError{OutcomeUnknown: true}}, state: "outcome_unknown", code: "native_result_unknown"},
		{name: "untyped", driver: &fakeNativeDriver{err: errors.New("lost")}, state: "outcome_unknown", code: "native_result_unknown"},
		{name: "reported failure", driver: &fakeNativeDriver{response: DriverResponse{Outcome: "failed", Code: "native_not_executed", Summary: "not executed"}}, state: "failed", code: "native_not_executed"},
		{name: "reported unknown", driver: &fakeNativeDriver{response: DriverResponse{Outcome: "outcome_unknown", Code: "native_result_unknown", Summary: "unknown"}}, state: "outcome_unknown", code: "native_result_unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := deliveryFixture()
			pump, err := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude"}}, store, test.driver)
			if err != nil {
				t.Fatal(err)
			}
			if err = pump.ExecutePending(context.Background()); err != nil {
				t.Fatal(err)
			}
			store.mu.Lock()
			outcome := store.finish[0]
			store.mu.Unlock()
			if outcome.State != test.state || outcome.Code != test.code {
				t.Fatalf("outcome = %+v", outcome)
			}
		})
	}
}

func TestDeliveryPumpDoesNotExecuteUncommittedDisposition(t *testing.T) {
	store := deliveryFixture()
	store.started.Disposition = "already_started"
	driver := &fakeNativeDriver{}
	pump, err := NewDeliveryPump(&fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude"}}, store, driver)
	if err != nil {
		t.Fatal(err)
	}
	if err = pump.ExecutePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	driver.mu.Lock()
	calls := driver.calls
	driver.mu.Unlock()
	store.mu.Lock()
	finishes := len(store.finish)
	store.mu.Unlock()
	if calls != 0 || finishes != 0 {
		t.Fatalf("calls=%d finishes=%d", calls, finishes)
	}
}

func deliveryFixture() *fakeDeliveryStore {
	pending := connectorchat.DeliveryDocument{ID: testDeliveryID, MethodID: QueueMethodID, ContractVersion: 1, Arguments: json.RawMessage(`{}`), State: "pending", Revision: 1}
	started := connectorchat.StartedDelivery{Disposition: "execute", Delivery: pending}
	started.Delivery.State = "executing"
	started.Delivery.Revision = 2
	started.Message.ID = "msg_test"
	started.Message.SenderMemberID = "mem_sender"
	started.Message.ChannelID = "chn_global"
	started.Message.Importance = "normal"
	started.Message.Content.Format = "text/plain"
	started.Message.Content.Text = "Do the work."
	return &fakeDeliveryStore{pending: []connectorchat.DeliveryDocument{pending}, started: started}
}

func contains(value, part string) bool {
	for index := 0; index+len(part) <= len(value); index++ {
		if value[index:index+len(part)] == part {
			return true
		}
	}
	return false
}

package hold

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type managedWakeFake struct {
	mu         sync.Mutex
	wakes      chan connectorchat.MailboxWake
	generation uint64
	status     localroom.AgentStatus
	fence      string
	prepare    func()
	afterFence func()
}

func (store *managedWakeFake) NextMailboxWake(ctx context.Context) (connectorchat.MailboxWake, error) {
	select {
	case wake := <-store.wakes:
		return wake, nil
	case <-ctx.Done():
		return connectorchat.MailboxWake{}, ctx.Err()
	}
}
func (store *managedWakeFake) IsCurrentSession(generation uint64) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	return generation == store.generation
}
func (store *managedWakeFake) DeliveryFenceState(context.Context) (string, error) {
	store.mu.Lock()
	fence, after := store.fence, store.afterFence
	store.mu.Unlock()
	if after != nil {
		after()
	}
	return fence, nil
}
func (store *managedWakeFake) PrepareWakePrompt(_ context.Context, wake connectorchat.MailboxWake) connectorchat.WakePrompt {
	prompt := connectorchat.WakePrompt{Summary: connectorchat.FormatMailboxSummary(wake.MailboxSummary)}
	if store.prepare == nil {
		return prompt
	}
	store.prepare()
	prompt.Content = "complete private mail"
	return prompt
}
func (store *managedWakeFake) UpdateStatus(_ context.Context, status localroom.AgentStatus) error {
	store.mu.Lock()
	store.status = status
	store.mu.Unlock()
	return nil
}

func testMailboxWake(kind, sender string) connectorchat.MailboxWake {
	wake := connectorchat.MailboxWake{Type: "mailbox.wake", Kind: kind, Generation: 1}
	wake.UnreadTotal = 1
	wake.Senders = []connectorchat.MailboxSender{{MemberID: "mem_sender", Label: sender}}
	if kind == "priority" {
		wake.UnreadPriority = 1
		wake.PriorityIDs = []string{"msg_priority"}
	}
	return wake
}

// managedWakeFixture answers each native call with the outcome listed for its
// action and records the calls in order.
type managedWakeFixture struct {
	pump     *managedWakePump
	store    *managedWakeFake
	calls    chan managedFrame
	outcomes map[string]string // method ID to receipt outcome
}

func newManagedWakeFixture(t *testing.T, activity string, methods ...ManagedMethod) *managedWakeFixture {
	t.Helper()
	fixture := &managedWakeFixture{store: &managedWakeFake{wakes: make(chan connectorchat.MailboxWake, 4), generation: 1, fence: "released"},
		calls: make(chan managedFrame, 8), outcomes: map[string]string{}}
	index := map[string]ManagedMethod{}
	kinds := map[string]string{}
	for _, method := range methods {
		index[method.NativeAction] = method
		kinds[method.MethodID] = method.ResponseKind
	}
	stream := &managedStream{pending: map[uint64]chan managedFrame{}}
	stream.encode = func(frame managedFrame) error {
		response := managedFrame{Kind: "delivery_response", ID: frame.ID, InputID: frame.InputID, Outcome: "succeeded"}
		switch fixture.outcomes[frame.Method] {
		case "failed":
			response.Outcome, response.Code, response.Summary = "failed", "not_started", "no effect"
		case "outcome_unknown":
			response.Outcome, response.Code, response.Summary = "outcome_unknown", "native_result_unknown", "unknown"
		default:
			if kinds[frame.Method] == "terminal_prompt" {
				response.StopReason = "end_turn"
			} else {
				response.Code = "native_message_queued"
			}
		}
		fixture.calls <- frame
		go stream.resolve(response)
		return nil
	}
	fixture.pump = newManagedWakePump(fixture.store, stream, index, "Fixture", activity)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { fixture.pump.run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return fixture
}

func (fixture *managedWakeFixture) expectCall(t *testing.T, method string) managedFrame {
	t.Helper()
	select {
	case frame := <-fixture.calls:
		if frame.Kind != "delivery_request" || frame.Method != method || !strings.HasPrefix(frame.InputID, "inp_") {
			t.Fatalf("native call = %+v, want %s", frame, method)
		}
		return frame
	case <-time.After(5 * time.Second):
		t.Fatalf("no native call to %s", method)
	}
	return managedFrame{}
}

func (fixture *managedWakeFixture) expectNoCall(t *testing.T) {
	t.Helper()
	select {
	case frame := <-fixture.calls:
		t.Fatalf("unexpected native call: %+v", frame)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestManagedWakeRetiredDuringFinalFenceReadNeverSubmits(t *testing.T) {
	start := ManagedMethod{NativeAction: "start", MethodID: "start", ResponseKind: "terminal_prompt"}
	fixture := newManagedWakeFixture(t, "idle", start)
	fixture.store.afterFence = func() {
		fixture.store.mu.Lock()
		fixture.store.generation = 2
		fixture.store.mu.Unlock()
	}
	fixture.pump.submit(context.Background(), testMailboxWake("normal", "Sender"))
	fixture.expectNoCall(t)
}

func TestManagedWakeUsesCompleteContentOnlyForIdleStart(t *testing.T) {
	fixture := newManagedWakeFixture(t, "idle", acpStart)
	fixture.store.prepare = func() {}
	fixture.store.wakes <- testMailboxWake("normal", "Alice")
	if call := fixture.expectCall(t, acpStart.MethodID); call.Text != "complete private mail" {
		t.Fatalf("idle start text = %q", call.Text)
	}
}

var (
	acpStart     = ManagedMethod{MethodID: "fixture/prompt", NativeAction: "start", ResponseKind: "terminal_prompt"}
	fixtureQueue = ManagedMethod{MethodID: "fixture/queue", NativeAction: "queue", ResponseKind: "queued"}
	fixtureSteer = ManagedMethod{MethodID: "fixture/steer", NativeAction: "steer", ResponseKind: "terminal_prompt"}
)

// An idle agent gets one content-free summary that starts a turn, under a
// fresh input ID for each wake-up.
func TestManagedWakeStartsAnIdleTurnWithTheSummary(t *testing.T) {
	fixture := newManagedWakeFixture(t, "idle", acpStart)
	fixture.store.wakes <- testMailboxWake("normal", "Alice")
	first := fixture.expectCall(t, acpStart.MethodID)
	if !strings.Contains(first.Text, "1 unread") || !strings.Contains(first.Text, "Alice") {
		t.Fatalf("wake text = %q", first.Text)
	}
	fixture.store.wakes <- testMailboxWake("normal", "Alice")
	if second := fixture.expectCall(t, acpStart.MethodID); second.InputID == first.InputID {
		t.Fatalf("input ID reused: %s", second.InputID)
	}
	fixture.expectNoCall(t)
}

// A priority wake-up steers a busy agent; a refused steer falls back to the
// queue. A normal wake-up to a busy agent queues.
func TestManagedPriorityWakeSteersThenQueues(t *testing.T) {
	fixture := newManagedWakeFixture(t, "busy", fixtureSteer, fixtureQueue)
	fixture.store.wakes <- testMailboxWake("priority", "Owner")
	fixture.expectCall(t, fixtureSteer.MethodID)
	fixture.expectNoCall(t)

	fixture.outcomes[fixtureSteer.MethodID] = "failed"
	fixture.store.wakes <- testMailboxWake("priority", "Owner")
	fixture.expectCall(t, fixtureSteer.MethodID)
	fixture.expectCall(t, fixtureQueue.MethodID)

	fixture.store.wakes <- testMailboxWake("normal", "Alice")
	fixture.expectCall(t, fixtureQueue.MethodID)
	fixture.expectNoCall(t)
}

// A route that can only start a turn holds a wake-up for a busy agent until
// the agent is idle.
func TestManagedWakeWaitsForIdleOnAStartOnlyRoute(t *testing.T) {
	fixture := newManagedWakeFixture(t, "busy", acpStart)
	fixture.store.wakes <- testMailboxWake("priority", "Owner")
	fixture.expectNoCall(t)
	if err := fixture.pump.observeStatus(context.Background(), managedFrame{Kind: "native_status", Status: "idle"}); err != nil {
		t.Fatal(err)
	}
	fixture.expectCall(t, acpStart.MethodID)
}

// A wake-up for an earlier session is dropped, and an uncertain call is
// never repeated: a wake-up carries no content to recover.
func TestManagedWakeDropsStaleAndUncertainWakeUps(t *testing.T) {
	fixture := newManagedWakeFixture(t, "busy", acpStart)
	fixture.store.wakes <- testMailboxWake("normal", "Alice")
	fixture.expectNoCall(t)
	fixture.store.mu.Lock()
	fixture.store.generation = 2
	fixture.store.mu.Unlock()
	if err := fixture.pump.observeStatus(context.Background(), managedFrame{Kind: "native_status", Status: "idle"}); err != nil {
		t.Fatal(err)
	}
	fixture.expectNoCall(t)

	fixture.outcomes[acpStart.MethodID] = "outcome_unknown"
	wake := testMailboxWake("normal", "Alice")
	wake.Generation = 2
	fixture.store.wakes <- wake
	fixture.expectCall(t, acpStart.MethodID)
	fixture.expectNoCall(t)
}

func TestManagedSupportDoesNotAdvertiseQueuePreferenceAsSteering(t *testing.T) {
	support, _, err := managedNativeMethods([]ManagedMethod{{MethodID: "fixture/followup", NativeAction: "queue", ResponseKind: "queued", DisplayLabel: "Followup", SuccessBoundary: "Queue accepted"}, {MethodID: "fixture/preference", NativeAction: "steer", ResponseKind: "queued", DisplayLabel: "Preference", SuccessBoundary: "Queue preference accepted"}})
	if err != nil || !support.Queue || support.Steer {
		t.Fatalf("support=%+v err=%v", support, err)
	}
}

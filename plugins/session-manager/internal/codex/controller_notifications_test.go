package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"
)

const (
	notificationThread = "00000000-0000-7000-8000-000000000201"
	notificationTurn   = "00000000-0000-7000-8000-000000000202"
	notificationOther  = "00000000-0000-7000-8000-000000000203"
)

// This transport exercises the actual reader/RPC paths without a native
// process. Its FIFO barrier acknowledges all notifications emitted before it.
type notificationTransport struct {
	incoming chan []byte
	closed   chan struct{}
	once     sync.Once
	mu       sync.Mutex
	reads    int
	thread   Thread
	readErr  bool
	readSeen chan struct{}
}

func (transport *notificationTransport) ReadMessage() ([]byte, error) {
	select {
	case message := <-transport.incoming:
		return message, nil
	case <-transport.closed:
		return nil, io.EOF
	}
}

func (transport *notificationTransport) WriteMessage(_ context.Context, message []byte) error {
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ThreadID     string `json:"threadId"`
			IncludeTurns bool   `json:"includeTurns"`
		} `json:"params"`
	}
	if err := json.Unmarshal(message, &request); err != nil {
		return err
	}
	result := any(map[string]any{})
	if request.Method == "thread/read" {
		transport.mu.Lock()
		transport.reads++
		transport.mu.Unlock()
		if transport.readSeen != nil {
			select {
			case transport.readSeen <- struct{}{}:
			default:
			}
		}
		if request.Params.ThreadID != notificationThread {
			return errors.New("fixture received a non-exact thread read")
		}
		if transport.readErr {
			return transport.emit(map[string]any{"id": request.ID, "error": map[string]any{"code": -32000, "message": "native history unavailable"}})
		}
		thread := transport.thread
		if !request.Params.IncludeTurns {
			thread.Turns = nil
		}
		result = map[string]any{"thread": thread}
	}
	return transport.emit(map[string]any{"id": request.ID, "result": result})
}

func (transport *notificationTransport) Close() error {
	transport.once.Do(func() { close(transport.closed) })
	return nil
}

func (transport *notificationTransport) emit(value any) error {
	message, err := json.Marshal(value)
	if err != nil {
		return err
	}
	select {
	case transport.incoming <- message:
		return nil
	case <-transport.closed:
		return io.EOF
	}
}

func notificationController(t *testing.T, turns []Turn) (*Controller, *notificationTransport) {
	t.Helper()
	transport := &notificationTransport{
		incoming: make(chan []byte, 64), closed: make(chan struct{}), readSeen: make(chan struct{}, 1),
		thread: Thread{ID: notificationThread, SessionID: notificationThread, Source: "appServer", Status: ThreadStatus{Type: "idle"}, Turns: turns},
	}
	controller := newController(transport, "", time.Second, true)
	go controller.readLoop()
	t.Cleanup(func() {
		if err := controller.Close(testContext(t)); err != nil {
			t.Error(err)
		}
	})
	return controller, transport
}

func emitChurn(t *testing.T, transport *notificationTransport, count int) {
	t.Helper()
	for index := range count {
		if err := transport.emit(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"delta": fmt.Sprint(index)}}); err != nil {
			t.Fatal(err)
		}
	}
}

func emitTerminal(t *testing.T, transport *notificationTransport, threadID, turnID, status string) {
	t.Helper()
	if err := transport.emit(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": threadID, "turn": Turn{ID: turnID, Status: status}}}); err != nil {
		t.Fatal(err)
	}
}

func notificationBarrier(t *testing.T, controller *Controller) {
	t.Helper()
	var response map[string]any
	if err := controller.call(testContext(t), "fixture/barrier", map[string]any{}, &response, false); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationChurnKeepsTransportUsableAndHistoryBounded(t *testing.T) {
	controller, transport := notificationController(t, nil)
	const count = 3*maximumNotifications + 17
	emitChurn(t, transport, count)
	notificationBarrier(t, controller)
	if _, err := controller.Read(testContext(t), notificationThread, false); err != nil {
		t.Fatalf("native RPC failed after ordinary notification churn: %v", err)
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if len(controller.notificationHistory) != maximumNotifications || cap(controller.notificationHistory) > 2*maximumNotifications || controller.notificationSequence != count || controller.terminalErr != nil {
		t.Fatalf("history length=%d capacity=%d sequence=%d terminal=%v", len(controller.notificationHistory), cap(controller.notificationHistory), controller.notificationSequence, controller.terminalErr)
	}
	if first := controller.notificationHistory[0].Sequence; first != count-maximumNotifications+1 {
		t.Fatalf("retention starts at %d", first)
	}
	for index, event := range controller.notificationHistory {
		if event.Sequence != uint64(count-maximumNotifications+1+index) {
			t.Fatalf("history sequence %d at index %d", event.Sequence, index)
		}
	}
}

func TestRetainedEarlyTerminalIsNonDestructiveForConcurrentWaiters(t *testing.T) {
	controller, transport := notificationController(t, nil)
	emitChurn(t, transport, maximumNotifications+3)
	emitTerminal(t, transport, notificationThread, notificationTurn, "completed")
	emitTerminal(t, transport, notificationThread, notificationOther, "failed")
	notificationBarrier(t, controller)

	var waiters sync.WaitGroup
	for _, id := range []string{notificationTurn, notificationTurn, notificationOther} {
		waiters.Add(1)
		go func() {
			defer waiters.Done()
			turn, err := controller.WaitTurnTerminal(testContext(t), notificationThread, id)
			if err != nil || turn.ID != id || !turn.Terminal() {
				t.Errorf("waiter for %s=%+v err=%v", id, turn, err)
			}
		}()
	}
	waiters.Wait()
	transport.mu.Lock()
	reads := transport.reads
	transport.mu.Unlock()
	if reads != 0 {
		t.Fatalf("retained exact terminals unnecessarily reconciled by %d reads", reads)
	}
	event, err := controller.WaitNotificationAfter(testContext(t), maximumNotifications+3)
	if err != nil || event.Method != "turn/completed" {
		t.Fatalf("terminal waiter removed observer evidence: %+v %v", event, err)
	}
}

func TestEvictedTerminalReconcilesOnlyExactNativeTurn(t *testing.T) {
	for _, status := range []string{"completed", "failed", "interrupted"} {
		t.Run(status, func(t *testing.T) {
			controller, transport := notificationController(t, []Turn{{ID: notificationOther, Status: "completed"}, {ID: notificationTurn, Status: status}})
			emitTerminal(t, transport, notificationThread, notificationTurn, status)
			emitChurn(t, transport, maximumNotifications+1)
			notificationBarrier(t, controller)
			turn, err := controller.WaitTurnTerminal(testContext(t), notificationThread, notificationTurn)
			if err != nil || turn.ID != notificationTurn || turn.Status != status {
				t.Fatalf("evicted exact terminal=%+v %v", turn, err)
			}
			transport.mu.Lock()
			reads := transport.reads
			transport.mu.Unlock()
			if reads != 1 {
				t.Fatalf("exact-read count=%d", reads)
			}
		})
	}
}

func TestEvictedTerminalWithoutNativeProofRemainsUnknown(t *testing.T) {
	for _, turns := range [][]Turn{nil, {{ID: notificationOther, Status: "completed"}}, {{ID: notificationTurn, Status: "inProgress"}}} {
		t.Run(fmt.Sprint(turns), func(t *testing.T) {
			controller, transport := notificationController(t, turns)
			emitTerminal(t, transport, notificationThread, notificationTurn, "completed")
			emitChurn(t, transport, maximumNotifications+1)
			notificationBarrier(t, controller)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			turn, err := controller.WaitTurnTerminal(ctx, notificationThread, notificationTurn)
			native, ok := AsControllerError(err)
			if !ok || native.Kind != ErrorTimeout || !native.OutcomeUnknown || native.DefiniteNoEffect || turn.ID != "" {
				t.Fatalf("invented terminal from idle/missing/nonterminal read: %+v %+v %v", turn, native, err)
			}
			if _, err := controller.Read(testContext(t), notificationThread, false); err != nil {
				t.Fatalf("waiter uncertainty poisoned shared transport: %v", err)
			}
		})
	}
}

func TestTerminalAfterGapReconciliationWakesIndependentWaiters(t *testing.T) {
	controller, transport := notificationController(t, nil)
	emitChurn(t, transport, maximumNotifications+1)
	notificationBarrier(t, controller)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			turn, err := controller.WaitTurnTerminal(testContext(t), notificationThread, notificationTurn)
			if err == nil && turn.Status != "completed" {
				err = fmt.Errorf("unexpected terminal %+v", turn)
			}
			results <- err
		}()
	}
	select {
	case <-transport.readSeen:
	case <-time.After(time.Second):
		t.Fatal("gap did not trigger exact native reconciliation")
	}
	emitTerminal(t, transport, notificationThread, notificationTurn, "completed")
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}

func TestTerminalGapReadFailureIsUnknownWithoutNativeRetry(t *testing.T) {
	controller, transport := notificationController(t, nil)
	transport.readErr = true
	emitChurn(t, transport, maximumNotifications+1)
	notificationBarrier(t, controller)
	_, err := controller.WaitTurnTerminal(testContext(t), notificationThread, notificationTurn)
	native, ok := AsControllerError(err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("gap read failure=%+v %v", native, err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if transport.reads != 1 {
		t.Fatalf("read failure was retried: %d", transport.reads)
	}
}

func TestChurnDoesNotWeakenInterruptAndSettingsGapReceipts(t *testing.T) {
	controller, transport := notificationController(t, nil)
	emitChurn(t, transport, maximumNotifications+1)
	emitTerminal(t, transport, notificationThread, notificationTurn, "interrupted")
	if err := transport.emit(map[string]any{"method": "thread/settings/updated", "params": map[string]any{
		"threadId": notificationThread, "threadSettings": map[string]any{"model": "fixture-model", "effort": "low"},
	}}); err != nil {
		t.Fatal(err)
	}
	notificationBarrier(t, controller)
	for name, wait := range map[string]func() error{
		"interrupt": func() error {
			return controller.waitForInterruptedNotification(testContext(t), 0, notificationThread, notificationTurn)
		},
		"settings": func() error {
			return controller.waitForSettingsNotification(testContext(t), 0, notificationThread, "fixture-model", "low")
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := wait()
			native, ok := AsControllerError(err)
			if !ok || native.Kind != ErrorProtocol || !native.OutcomeUnknown || native.DefiniteNoEffect {
				t.Fatalf("strict receipt accepted a retained event across a gap: %+v %v", native, err)
			}
		})
	}
	if _, err := controller.Read(testContext(t), notificationThread, false); err != nil {
		t.Fatalf("receipt gap poisoned transport: %v", err)
	}
}

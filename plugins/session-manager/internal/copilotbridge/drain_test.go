package copilotbridge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type drainReceiptWriter struct {
	mu   sync.Mutex
	text strings.Builder
}

func (writer *drainReceiptWriter) Write(value []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	return writer.text.Write(value)
}
func (*drainReceiptWriter) Close() error { return nil }
func (writer *drainReceiptWriter) frames(t *testing.T) []streamFrame {
	t.Helper()
	writer.mu.Lock()
	defer writer.mu.Unlock()
	var result []streamFrame
	for _, line := range strings.Split(strings.TrimSpace(writer.text.String()), "\n") {
		if line == "" {
			continue
		}
		var frame streamFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		result = append(result, frame)
	}
	return result
}

func TestGracefulDrainRegistersBeforePromptAndKeepsReceiptsAlive(t *testing.T) {
	controller := &blockingPromptController{started: make(chan struct{}), release: make(chan struct{})}
	writes := &drainReceiptWriter{}
	bridge := &Bridge{sessionID: bridgeSessionID, controller: controller, holdInput: writes, deliveries: make(map[string]*deliveryExecution)}
	request := streamFrame{ID: 1, InputID: "inp_one", Text: "admitted work"}
	// executePrompt's first lock is the deterministic pre-Prompt cut. The
	// production admission helper must register both goroutines before it.
	bridge.mu.Lock()
	bridge.startDelivery(context.Background(), request)
	request.ID = 2
	bridge.startDelivery(context.Background(), request)
	bridge.deliveryMu.Lock()
	admitted := bridge.admitted
	bridge.deliveryMu.Unlock()
	if admitted != 2 {
		bridge.mu.Unlock()
		t.Fatalf("admitted=%d", admitted)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	err := bridge.Drain(ctx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || controller.calls.Load() != 0 {
		bridge.mu.Unlock()
		t.Fatalf("drain=%v native calls=%d", err, controller.calls.Load())
	}
	bridge.mu.Unlock()
	select {
	case <-controller.started:
	case <-time.After(time.Second):
		t.Fatal("admitted native prompt did not start")
	}
	// A timed-out drain has not torn down the response path. Late input fails
	// definitely without another native call, while admitted duplicates settle.
	bridge.startDelivery(context.Background(), streamFrame{ID: 3, InputID: "inp_late", Text: "must not run"})
	// The gate must recognize a duplicate that arrives after fencing but
	// before the original execution settles. It may not claim no effect.
	request.ID = 4
	bridge.startDelivery(context.Background(), request)
	close(controller.release)
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := bridge.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if controller.calls.Load() != 1 {
		t.Fatalf("native calls=%d", controller.calls.Load())
	}
	// Completed proof also remains replayable after drain completion, without
	// adding another native effect or reopening the drained execution count.
	request.ID = 5
	bridge.startDelivery(context.Background(), request)
	bridge.startDelivery(context.Background(), streamFrame{ID: 6, InputID: request.InputID, Text: "divergent content"})
	responses := map[uint64]streamFrame{}
	for _, frame := range writes.frames(t) {
		if frame.Kind == "delivery_response" {
			responses[frame.ID] = frame
		}
	}
	if responses[1].Outcome != "succeeded" || responses[2].Outcome != "succeeded" || responses[3].Outcome != "failed" || responses[3].Code != "native_not_executed" || responses[4].Outcome != "succeeded" || responses[5].Outcome != "succeeded" || responses[6].Code != "delivery_conflict" {
		t.Fatalf("responses=%+v", responses)
	}
	bridge.deliveryMu.Lock()
	remaining := bridge.admitted
	bridge.deliveryMu.Unlock()
	if remaining != 0 {
		t.Fatalf("drain left %d admitted executions", remaining)
	}
}

func TestForcedBridgeCloseDoesNotWaitForNativeTask(t *testing.T) {
	bridge, err := Listen(context.Background(), Options{TeamupExecutable: fakeTeamup(t), Directory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	controller := &blockingPromptController{started: make(chan struct{}), release: make(chan struct{})}
	if err := bridge.SetManagedContext(fixtureManagedContext("copilot")); err != nil {
		t.Fatal(err)
	}
	if err := bridge.Bind(bridgeSessionID, controller); err != nil {
		t.Fatal(err)
	}
	bridge.startDelivery(context.Background(), streamFrame{ID: 1, InputID: "inp_work", Text: "long work"})
	select {
	case <-controller.started:
	case <-time.After(time.Second):
		t.Fatal("native task did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := bridge.Close(ctx); err != nil {
		t.Fatalf("forced cleanup waited for native task: %v", err)
	}
	bridge.startDelivery(context.Background(), streamFrame{ID: 2, InputID: "inp_late", Text: "must not run"})
	close(controller.release)
	if err := bridge.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if controller.calls.Load() != 1 {
		t.Fatalf("forced Close admitted new native input: calls=%d", controller.calls.Load())
	}
}

package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

type boundedWriter struct {
	mu        sync.Mutex
	count     int
	err       error
	deadlines []time.Time
	writes    int
}

func (w *boundedWriter) Close() error { return nil }
func (w *boundedWriter) SetWriteDeadline(at time.Time) error {
	w.mu.Lock()
	w.deadlines = append(w.deadlines, at)
	w.mu.Unlock()
	return nil
}
func (w *boundedWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes++
	count := w.count
	if count < 0 || count > len(data) {
		count = len(data)
	}
	return count, w.err
}

func boundedController(writer io.WriteCloser) *Controller {
	return &Controller{stdin: writer, deliveries: make(map[string]*delivery), controls: make(map[string]chan controlOutcome),
		sessionID: scriptedSession, initialized: true, capabilities: map[string]bool{"interrupt_receipt_v1": true},
		notify: make(chan struct{}), done: make(chan struct{}), closeGrace: time.Millisecond}
}

func assertDefinite(t *testing.T, err error) {
	t.Helper()
	native, ok := AsControllerError(err)
	if !ok || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("want definite no effect, got %#v %v", native, err)
	}
}

func TestBoundedWriteContextAddsDefaultDeadline(t *testing.T) {
	started := time.Now()
	ctx, cancel := boundedWriteContext(context.Background())
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("background write context has no deadline")
	}
	if delay := deadline.Sub(started); delay < 9*time.Second || delay > 11*time.Second {
		t.Fatalf("default write deadline delay = %v, want approximately 10s", delay)
	}
}

func TestSubmitAndInterruptCancelWhileWriterSlotHeld(t *testing.T) {
	for _, operation := range []string{"submit", "interrupt"} {
		t.Run(operation, func(t *testing.T) {
			writer := &boundedWriter{count: -1}
			controller := boundedController(writer)
			id := "11111111-1111-4111-8111-111111111111"
			if operation == "interrupt" {
				controller.deliveries[id] = &delivery{queued: true, sessionID: scriptedSession}
			}
			controller.writerSlot() <- struct{}{}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			var err error
			if operation == "submit" {
				_, err = controller.Submit(ctx, id, "held")
			} else {
				err = controller.Interrupt(ctx, id)
			}
			assertDefinite(t, err)
			<-controller.writerSlot()
			if writer.writes != 0 || len(controller.writerSlot()) != 0 {
				t.Fatalf("write/slot leaked: writes=%d slot=%d", writer.writes, len(controller.writerSlot()))
			}
			if operation == "submit" {
				if _, found := controller.deliveries[id]; found {
					t.Fatal("definite submit retained delivery")
				}
			} else if len(controller.controls) != 0 {
				t.Fatal("definite interrupt retained control")
			}
		})
	}
}

func TestZeroByteTimeoutClearsDeadlineAndNextWriteWorks(t *testing.T) {
	writer := &boundedWriter{count: 0, err: os.ErrDeadlineExceeded}
	controller := boundedController(writer)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := controller.writeBounded(ctx, "submit", map[string]any{"type": "user"})
	assertDefinite(t, err)
	writer.mu.Lock()
	writer.count, writer.err = -1, nil
	deadlines := append([]time.Time(nil), writer.deadlines...)
	writer.mu.Unlock()
	if len(deadlines) < 2 || !deadlines[len(deadlines)-1].IsZero() || len(controller.writerSlot()) != 0 {
		t.Fatalf("deadline/slot not cleared: %#v slot=%d", deadlines, len(controller.writerSlot()))
	}
	if err = controller.writeBounded(context.Background(), "submit", map[string]any{"type": "user"}); err != nil {
		t.Fatalf("next write: %v", err)
	}
}

func TestPartialSubmitAndInterruptFailControllerAndStayUnknown(t *testing.T) {
	for _, operation := range []string{"submit", "interrupt"} {
		t.Run(operation, func(t *testing.T) {
			writer := &boundedWriter{count: 1, err: io.ErrShortWrite}
			controller := boundedController(writer)
			id := "11111111-1111-4111-8111-111111111111"
			if operation == "interrupt" {
				controller.deliveries[id] = &delivery{queued: true, sessionID: scriptedSession}
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			var err error
			if operation == "submit" {
				_, err = controller.Submit(ctx, id, "partial")
			} else {
				err = controller.Interrupt(ctx, id)
			}
			native, ok := AsControllerError(err)
			if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect || controller.terminalErr == nil || len(controller.writerSlot()) != 0 {
				t.Fatalf("partial classification=%#v terminal=%v slot=%d", native, controller.terminalErr, len(controller.writerSlot()))
			}
		})
	}
}

func TestCompleteCancelledSubmitIsRetainedAndNeverReplayed(t *testing.T) {
	writer := &boundedWriter{count: -1}
	controller := boundedController(writer)
	id := "11111111-1111-4111-8111-111111111111"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := controller.Submit(ctx, id, "complete")
	native, ok := AsControllerError(err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("classification=%#v err=%v", native, err)
	}
	if controller.deliveries[id] == nil || writer.writes != 1 {
		t.Fatalf("delivery/writes=%#v/%d", controller.deliveries[id], writer.writes)
	}
	if _, err = controller.Submit(context.Background(), id, "complete"); err == nil {
		t.Fatal("cancelled complete write replayed")
	}
	if writer.writes != 1 {
		t.Fatalf("replay wrote again: %d", writer.writes)
	}
}

func TestCompleteCancelledInterruptKeepsAndCleansLateReceipt(t *testing.T) {
	writer := &boundedWriter{count: -1}
	controller := boundedController(writer)
	id := "11111111-1111-4111-8111-111111111111"
	controller.deliveries[id] = &delivery{queued: true, sessionID: scriptedSession}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := controller.Interrupt(ctx, id)
	native, ok := AsControllerError(err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("classification=%#v err=%v", native, err)
	}
	var requestID string
	for key := range controller.controls {
		requestID = key
	}
	if requestID == "" {
		t.Fatal("complete interrupt did not retain receipt correlation")
	}
	response, _ := json.Marshal(map[string]any{"subtype": "success", "request_id": requestID, "response": map[string]any{}})
	if err = controller.accept(streamEnvelope{Type: "control_response", Response: response}); err != nil {
		t.Fatal(err)
	}
	if len(controller.controls) != 0 {
		t.Fatal("late interrupt receipt did not clean correlation")
	}
}

func TestZeroByteBrokenInputFailsControllerWithoutEffect(t *testing.T) {
	writer := &boundedWriter{count: 0, err: errors.New("closed input")}
	controller := boundedController(writer)
	_, err := controller.Submit(context.Background(), "11111111-1111-4111-8111-111111111111", "broken")
	assertDefinite(t, err)
	if controller.terminalErr == nil {
		t.Fatal("broken native input did not fail controller")
	}
}

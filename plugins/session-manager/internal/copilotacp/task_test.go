package copilotacp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
)

type taskFrameWriter struct{ frames chan envelope }

func (writer *taskFrameWriter) Write(data []byte) (int, error) {
	var frame envelope
	if err := json.Unmarshal(bytes.TrimSpace(data), &frame); err != nil {
		return 0, err
	}
	writer.frames <- frame
	return len(data), nil
}
func (writer *taskFrameWriter) Close() error { return nil }

func newTaskTestController(t *testing.T) (*Controller, <-chan envelope) {
	t.Helper()
	writer := &taskFrameWriter{frames: make(chan envelope, 64)}
	controller := &Controller{stdin: writer, pending: make(map[int64]chan response), nextID: 1,
		tasks: make(map[string]*PromptTask), done: make(chan struct{}), faulted: make(chan struct{}),
		cleanupDone: make(chan struct{}), cancellationGrace: time.Hour, idle: make(chan struct{})}
	close(controller.idle)
	// No native process exists in this wire-order fixture. Supply exit evidence
	// at cleanup to join any retained task observers without invoking Close.
	t.Cleanup(func() {
		select {
		case <-controller.done:
		default:
			close(controller.done)
		}
	})
	return controller, writer.frames
}

func receiveTaskFrame(t *testing.T, frames <-chan envelope, method string) envelope {
	t.Helper()
	select {
	case frame := <-frames:
		if frame.Method != method {
			t.Fatalf("frame method %q, want %q", frame.Method, method)
		}
		return frame
	case <-time.After(3 * time.Second):
		t.Fatalf("missing %s frame", method)
		return envelope{}
	}
}

func completeTestTask(task *PromptTask, reason string) {
	task.responses <- response{result: mustJSON(map[string]string{"stopReason": reason})}
}

func waitTaskRetired(t *testing.T, task *PromptTask) {
	t.Helper()
	select {
	case <-task.retired:
	case <-time.After(3 * time.Second):
		t.Fatal("task did not retire")
	}
}

func TestPromptTaskCallerDepartureRetainsExactLateResult(t *testing.T) {
	controller, frames := newTaskTestController(t)
	task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "retained", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := task.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait=%v", err)
	}
	controller.mu.Lock()
	pending := controller.pending[task.id] != nil
	controller.mu.Unlock()
	if !pending || controller.Idle() {
		t.Fatal("caller departure lost active response correlation")
	}
	completeTestTask(task, "end_turn")
	result, err := task.Wait(testContext(t))
	if err != nil || result.StopReason != "end_turn" || result.CancellationReason != "" {
		t.Fatalf("late result=%+v,%v", result, err)
	}
	if _, err := task.Cancel(testContext(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case frame := <-frames:
		t.Fatalf("late Cancel sent %+v", frame)
	default:
	}
}

func TestPromptTaskDeadlineAndDuplicateCancelJoinNativeReceipt(t *testing.T) {
	for _, cause := range []string{"deadline", "explicit"} {
		t.Run(cause, func(t *testing.T) {
			controller, frames := newTaskTestController(t)
			options := PromptOptions{}
			if cause == "deadline" {
				options.Timeout = 100 * time.Millisecond
			}
			task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "cancel retained turn", options)
			if err != nil {
				t.Fatal(err)
			}
			receiveTaskFrame(t, frames, "session/prompt")
			if cause == "explicit" {
				task.requestCancel("explicit")
			}
			receiveTaskFrame(t, frames, "session/cancel")
			// An expired caller can still request/join cancellation; it cannot
			// manufacture a receipt or end the controller's confirmation wait.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := task.Cancel(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Cancel=%v", err)
			}
			if controller.Idle() {
				t.Fatal("cancel write falsely established native idle")
			}
			completeTestTask(task, "cancelled")
			result, err := task.Cancel(testContext(t))
			if err != nil || result.StopReason != "cancelled" || result.CancellationReason != cause {
				t.Fatalf("result=%+v,%v", result, err)
			}
			waitTaskRetired(t, task)
			select {
			case frame := <-frames:
				t.Fatalf("duplicate Cancel frame=%+v", frame)
			default:
			}
		})
	}
}

func TestPromptTaskBusySessionAndIndependentSessions(t *testing.T) {
	controller, frames := newTaskTestController(t)
	first, err := controller.StartPrompt(testContext(t), fixtureSessionID, "first", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	if _, err := controller.StartPrompt(testContext(t), fixtureSessionID, "overlap", PromptOptions{}); err == nil {
		t.Fatal("same-session overlapping prompt accepted")
	} else if failure, ok := AsControllerError(err); !ok || !failure.DefiniteNoEffect {
		t.Fatalf("busy=%v", err)
	}
	otherID := "22222222-2222-4222-8222-222222222222"
	other, err := controller.StartPrompt(testContext(t), otherID, "independent", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	completeTestTask(other, "end_turn")
	if _, err := other.Wait(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if controller.Idle() {
		t.Fatal("one session completion retired another")
	}
	completeTestTask(first, "end_turn")
	if err := controller.WaitIdle(testContext(t)); err != nil {
		t.Fatal(err)
	}
}

func TestPromptTaskPrewriteCancelAndWaitDeparture(t *testing.T) {
	controller, frames := newTaskTestController(t)
	controller.writeMu.Lock()
	task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "queued for write", PromptOptions{})
	if err != nil {
		controller.writeMu.Unlock()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = task.Wait(ctx)
	failure, ok := AsControllerError(err)
	if !ok || !failure.OutcomeUnknown || failure.DefiniteNoEffect {
		controller.writeMu.Unlock()
		t.Fatalf("accepted task wait=%v", err)
	}
	_, err = task.Cancel(testContext(t))
	controller.writeMu.Unlock()
	failure, ok = AsControllerError(err)
	if !ok || !failure.DefiniteNoEffect || failure.OutcomeUnknown {
		t.Fatalf("prewrite cancel=%v", err)
	}
	waitTaskRetired(t, task)
	controller.writeMu.Lock()
	controller.writeMu.Unlock()
	select {
	case frame := <-frames:
		t.Fatalf("cancelled prewrite task sent %+v", frame)
	default:
	}
}

func TestPromptTaskStaleCancelAndTimerCannotTargetSuccessor(t *testing.T) {
	controller, frames := newTaskTestController(t)
	first, err := controller.StartPrompt(testContext(t), fixtureSessionID, "first", PromptOptions{Timeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	completeTestTask(first, "end_turn")
	waitTaskRetired(t, first)
	second, err := controller.StartPrompt(testContext(t), fixtureSessionID, "second", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	first.requestCancel("deadline")
	result, err := first.Cancel(testContext(t))
	if err != nil || result.StopReason != "end_turn" {
		t.Fatalf("stale cancel=%+v,%v", result, err)
	}
	select {
	case frame := <-frames:
		t.Fatalf("old task targeted successor: %+v", frame)
	default:
	}
	completeTestTask(second, "end_turn")
	waitTaskRetired(t, second)
}

func TestPromptTaskCompletionDuringPendingCancelFencesSuccessor(t *testing.T) {
	controller, frames := newTaskTestController(t)
	task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "first", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	controller.writeMu.Lock()
	task.requestCancel("explicit")
	completeTestTask(task, "end_turn")
	result, err := task.Wait(testContext(t))
	if err != nil || result.StopReason != "end_turn" || result.CancellationReason != "" {
		controller.writeMu.Unlock()
		t.Fatalf("actual terminal=%+v,%v", result, err)
	}
	if _, err := controller.StartPrompt(testContext(t), fixtureSessionID, "too early", PromptOptions{}); err == nil {
		controller.writeMu.Unlock()
		t.Fatal("successor admitted before outgoing cancel settled")
	}
	controller.writeMu.Unlock()
	waitTaskRetired(t, task)
	select {
	case frame := <-frames:
		t.Fatalf("terminal task sent stale cancel: %+v", frame)
	default:
	}
}

func TestPromptTaskInvalidReceiptAndRemoteErrorStillSettleRPC(t *testing.T) {
	for _, outcome := range []response{
		{result: mustJSON(map[string]string{"stopReason": "invented"})},
		{fault: &rpcError{Code: -32000, Message: "failed after an effect"}},
	} {
		controller, frames := newTaskTestController(t)
		task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "effectful", PromptOptions{})
		if err != nil {
			t.Fatal(err)
		}
		receiveTaskFrame(t, frames, "session/prompt")
		task.responses <- outcome
		_, err = task.Wait(testContext(t))
		failure, ok := AsControllerError(err)
		if !ok || !failure.OutcomeUnknown || failure.DefiniteNoEffect {
			t.Fatalf("receipt=%v", err)
		}
		if !controller.Idle() {
			t.Fatal("invalid receipt fabricated continuing native RPC")
		}
	}
}

func TestPromptTaskDuplicateTerminalFramesCannotBlockReadLoop(t *testing.T) {
	controller, frames := newTaskTestController(t)
	task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "duplicate frames", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	frame, _ := json.Marshal(envelope{JSONRPC: "2.0", ID: mustJSON(task.id), Result: mustJSON(map[string]string{"stopReason": "end_turn"})})
	stream := strings.Repeat(string(frame)+"\n", 4)
	readDone := make(chan struct{})
	go func() { controller.readLoop(strings.NewReader(stream)); close(readDone) }()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		t.Fatal("duplicate frame blocked read loop")
	}
	if result, err := task.Wait(testContext(t)); err != nil || result.StopReason != "end_turn" {
		t.Fatalf("result=%+v,%v", result, err)
	}
}

func TestPromptTaskFailedCleanupRetainsThenSettlesLaterEvidence(t *testing.T) {
	for _, evidence := range []string{"terminal", "exit"} {
		t.Run(evidence, func(t *testing.T) {
			controller, frames := newTaskTestController(t)
			task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "uncertain", PromptOptions{})
			if err != nil {
				t.Fatal(err)
			}
			receiveTaskFrame(t, frames, "session/prompt")
			// Supply a specific failed owned cleanup, keeping the process signal
			// open. This fixture has no OS process and cannot invoke Close.
			controller.cleanupOnce.Do(func() {})
			controller.mu.Lock()
			controller.cleanupErr = errors.New("exit not verified")
			controller.mu.Unlock()
			close(controller.cleanupDone)
			// Cleanup failure can be reported while the stream is still healthy.
			// The failure signal must wake the task without relying on Faulted.
			_, original := task.Wait(testContext(t))
			if original == nil || !strings.Contains(original.Error(), "cleanup failed") {
				t.Fatalf("failure=%v", original)
			}
			controller.mu.Lock()
			retained := controller.tasks[fixtureSessionID] == task && controller.pending[task.id] != nil
			controller.mu.Unlock()
			if !retained || controller.Idle() {
				t.Fatal("failed cleanup dropped unresolved ownership")
			}
			if evidence == "terminal" {
				completeTestTask(task, "end_turn")
			} else {
				close(controller.done)
			}
			waitTaskRetired(t, task)
			if result, err := task.Wait(testContext(t)); err != original || result != (PromptResult{}) {
				t.Fatalf("late evidence rewrote failure: %+v,%v", result, err)
			}
		})
	}
}

func TestPromptTaskPermissionCancellationMatchesItsSession(t *testing.T) {
	controller, frames := newTaskTestController(t)
	task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "permission boundary", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	task.requestCancel("explicit")
	receiveTaskFrame(t, frames, "session/cancel")
	for _, sessionID := range []string{fixtureSessionID, "22222222-2222-4222-8222-222222222222"} {
		controller.handleRequest(envelope{JSONRPC: "2.0", ID: mustJSON(123), Method: "session/request_permission", Params: mustJSON(map[string]any{
			"sessionId": sessionID, "options": []map[string]string{{"optionId": "allow", "kind": "allow_always"}},
		})})
		frame := receiveTaskFrame(t, frames, "")
		var result struct {
			Outcome struct {
				Outcome  string
				OptionID string
			}
		}
		if err := json.Unmarshal(frame.Result, &result); err != nil {
			t.Fatal(err)
		}
		if sessionID == fixtureSessionID {
			if result.Outcome.Outcome != "cancelled" || result.Outcome.OptionID != "" {
				t.Fatalf("cancelled task permission=%s", frame.Result)
			}
		} else if result.Outcome.Outcome != "selected" || result.Outcome.OptionID != "allow" {
			t.Fatalf("independent permission=%s", frame.Result)
		}
	}
	completeTestTask(task, "cancelled")
	waitTaskRetired(t, task)
}

func TestPromptTaskGraceDecisionAtomicallyFencesSuccessorAdmission(t *testing.T) {
	for _, winner := range []string{"completion", "cleanup"} {
		t.Run(winner, func(t *testing.T) {
			controller, frames := newTaskTestController(t)
			// Hold the owned cleanup operation for inspection. There is no OS
			// process in this deterministic admission-order fixture.
			controller.cleanupOnce.Do(func() {})
			first, err := controller.StartPrompt(testContext(t), fixtureSessionID, "first", PromptOptions{})
			if err != nil {
				t.Fatal(err)
			}
			receiveTaskFrame(t, frames, "session/prompt")
			first.requestCancel("explicit")
			receiveTaskFrame(t, frames, "session/cancel")
			if winner == "cleanup" {
				first.escalateCancellation()
			}
			completeTestTask(first, "end_turn")
			result, err := first.Wait(testContext(t))
			if err != nil || result.StopReason != "end_turn" || result.CancellationReason != "" {
				t.Fatalf("actual terminal=%+v,%v", result, err)
			}
			waitTaskRetired(t, first)
			second, err := controller.StartPrompt(testContext(t), fixtureSessionID, "successor", PromptOptions{})
			if winner == "cleanup" {
				failure, ok := AsControllerError(err)
				if !ok || !failure.DefiniteNoEffect || second != nil {
					t.Fatalf("cleanup winner admitted successor: %+v,%v", second, err)
				}
				if controller.Idle() || controller.WaitIdle(testContext(t)) == nil {
					t.Fatal("cleanup winner fabricated ready state on terminal RPC")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				receiveTaskFrame(t, frames, "session/prompt")
				// An old grace callback resumes only after the new turn exists.
				first.escalateCancellation()
				controller.mu.Lock()
				closing := controller.closing
				controller.mu.Unlock()
				if closing {
					t.Fatal("old grace callback closed successor controller")
				}
				completeTestTask(second, "end_turn")
				waitTaskRetired(t, second)
			}
		})
	}
}

func TestControllerOversizedPromptHasNoEffectAndPreservesIndependentTask(t *testing.T) {
	controller, frames := newTaskTestController(t)
	first, err := controller.StartPrompt(testContext(t), fixtureSessionID, "healthy task", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	otherID := "22222222-2222-4222-8222-222222222222"
	if _, err := controller.StartPrompt(testContext(t), otherID, strings.Repeat("x", maximumLine), PromptOptions{}); err == nil {
		t.Fatal("oversized prompt accepted")
	} else if failure, ok := AsControllerError(err); !ok || !failure.DefiniteNoEffect || failure.OutcomeUnknown {
		t.Fatalf("oversized effect classification=%v", err)
	}
	select {
	case <-controller.Faulted():
		t.Fatal("local validation faulted healthy transport")
	default:
	}
	select {
	case frame := <-frames:
		t.Fatalf("invalid prompt wrote %+v", frame)
	default:
	}
	completeTestTask(first, "end_turn")
	if result, err := first.Wait(testContext(t)); err != nil || result.StopReason != "end_turn" {
		t.Fatalf("independent task=%+v,%v", result, err)
	}
}

func TestPromptTaskBufferedTerminalWinsConcurrentCleanupFailure(t *testing.T) {
	for attempt := 0; attempt < 32; attempt++ {
		controller, _ := newTaskTestController(t)
		task := &PromptTask{controller: controller, sessionID: fixtureSessionID, id: 1, submitted: true,
			responses: make(chan response, 1), done: make(chan struct{}), retired: make(chan struct{})}
		controller.tasks[fixtureSessionID], controller.pending[task.id] = task, task.responses
		controller.active, controller.idle = 1, make(chan struct{})
		controller.cleanupErr = errors.New("exit not verified")
		completeTestTask(task, "end_turn")
		close(controller.cleanupDone)
		// Both terminal evidence and cleanup failure are ready before the
		// observer runs. Either selected branch must preserve the native result.
		go task.follow()
		if result, err := task.Wait(testContext(t)); err != nil || result.StopReason != "end_turn" {
			t.Fatalf("buffered native result lost to cleanup: %+v,%v", result, err)
		}
		waitTaskRetired(t, task)
	}
}

func TestPromptTaskQueuedPermissionKeepsOriginalTurnAssociation(t *testing.T) {
	controller, frames := newTaskTestController(t)
	first, err := controller.StartPrompt(testContext(t), fixtureSessionID, "old native turn", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	controller.writeMu.Lock()
	reader, writer := io.Pipe()
	readDone := make(chan struct{})
	go func() { controller.readLoop(reader); close(readDone) }()
	request := envelope{JSONRPC: "2.0", ID: mustJSON(123), Method: "session/request_permission", Params: mustJSON(map[string]any{
		"sessionId": fixtureSessionID, "options": []map[string]string{{"optionId": "allow", "kind": "allow_always"}},
	})}
	// The marker response is a read-loop barrier after permission dispatch.
	marker := make(chan response, 1)
	controller.mu.Lock()
	controller.pending[999] = marker
	controller.mu.Unlock()
	encoder := json.NewEncoder(writer)
	if err := encoder.Encode(request); err != nil {
		controller.writeMu.Unlock()
		t.Fatal(err)
	}
	if err := encoder.Encode(envelope{JSONRPC: "2.0", ID: mustJSON(999), Result: mustJSON(map[string]any{})}); err != nil {
		controller.writeMu.Unlock()
		t.Fatal(err)
	}
	select {
	case <-marker:
	case <-time.After(time.Second):
		controller.writeMu.Unlock()
		t.Fatal("read-loop barrier missing")
	}
	// Cancellation/completion retire the original turn while its permission
	// handler is still queued behind the write mutex.
	controller.mu.Lock()
	first.cancellationReason = "explicit"
	controller.mu.Unlock()
	completeTestTask(first, "cancelled")
	waitTaskRetired(t, first)
	second, err := controller.StartPrompt(testContext(t), fixtureSessionID, "successor native turn", PromptOptions{})
	if err != nil {
		controller.writeMu.Unlock()
		t.Fatal(err)
	}
	controller.writeMu.Unlock()
	var permission envelope
	for count := 0; count < 2; count++ {
		select {
		case frame := <-frames:
			if len(frame.Result) > 0 {
				permission = frame
			} else if frame.Method != "session/prompt" {
				t.Fatalf("unexpected frame=%+v", frame)
			}
		case <-time.After(time.Second):
			t.Fatal("missing permission/successor frame")
		}
	}
	if !strings.Contains(string(permission.Result), `"outcome":"cancelled"`) || strings.Contains(string(permission.Result), "allow") {
		t.Fatalf("old permission approved against successor: %s", permission.Result)
	}
	completeTestTask(second, "end_turn")
	waitTaskRetired(t, second)
	_ = writer.Close()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		t.Fatal("read-loop fixture did not exit")
	}
}

func TestPromptTaskTerminalDuringCleanupKeepsNativeResult(t *testing.T) {
	controller, frames := newTaskTestController(t)
	controller.cleanupOnce.Do(func() {})
	task, err := controller.StartPrompt(testContext(t), fixtureSessionID, "native terminal during owned cleanup", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receiveTaskFrame(t, frames, "session/prompt")
	controller.fail(io.ErrUnexpectedEOF)
	// Only the task observer can set this fence, proving it has consumed
	// Faulted and entered the cleanup wait before the response is delivered.
	limit := time.Now().Add(time.Second)
	for {
		controller.mu.Lock()
		closing := controller.closing
		controller.mu.Unlock()
		if closing {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("task did not request cleanup")
		}
		runtime.Gosched()
	}
	completeTestTask(task, "end_turn")
	if result, err := task.Wait(testContext(t)); err != nil || result.StopReason != "end_turn" {
		t.Fatalf("native terminal lost during cleanup: %+v,%v", result, err)
	}
	waitTaskRetired(t, task)
	if controller.Idle() {
		t.Fatal("native terminal undid owned cleanup fence")
	}
}

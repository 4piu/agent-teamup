package codexdriver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog/turnlogtest"
)

// waiterController adds the end-of-turn observation to the fake.
type waiterController struct {
	*fakeController
	terminal codex.Turn
	waitErr  error
	waited   chan struct{}
}

func (w *waiterController) WaitTurnTerminal(ctx context.Context, threadID, turnID string) (codex.Turn, error) {
	if w.waited != nil {
		<-w.waited
	}
	return w.terminal, w.waitErr
}

func recordingDriver(t *testing.T, control Controller) (*Driver, *turnlogtest.FakeRecorder) {
	t.Helper()
	driver := newTestDriver(t, control)
	recorder := turnlogtest.NewFakeRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	driver.SetRecorder(recorder, ctx)
	return driver, recorder
}

func startRequest() Request {
	request := testRequest()
	request.MethodID, request.Text = StartTurnMethodID, "Start new work."
	return request
}

// The record exists before the native call, and the native end closes it.
func TestWakeIsRecordedBeforeTheNativeCallAndEndsWithTheNativeTerminal(t *testing.T) {
	inner := &fakeController{
		thread:    codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}},
		startTurn: codex.Turn{ID: testTurn, Status: "inProgress"},
	}
	waited := make(chan struct{})
	control := &waiterController{fakeController: inner, terminal: codex.Turn{ID: testTurn, Status: "failed",
		Error: json.RawMessage(`{"message":"limit reached","codexErrorInfo":"usageLimitExceeded"}`)}, waited: waited}
	driver, recorder := recordingDriver(t, control)
	recorder.OnSubmit = func() {
		inner.mu.Lock()
		defer inner.mu.Unlock()
		if inner.startCalls != 0 {
			t.Error("the record was written after the native call")
		}
	}
	response := driver.Execute(context.Background(), startRequest())
	if response.Outcome != "succeeded" {
		t.Fatalf("response = %+v", response)
	}
	turn := recorder.Only()
	if turn == nil || turn.Submission.Trigger != turnlog.TriggerWake || turn.Submission.NativeInputID != testInput || turn.Submission.NativeKey != testInput ||
		turn.Submission.NativeSessionID != testThread || turn.Submission.BindingID != testBinding || turn.NativeTurnID != testTurn || !turn.Started {
		t.Fatalf("recorded = %+v", turn)
	}
	if want, size := turnlog.Digest("Start new work."); turn.Submission.TextSHA256 != want || turn.Submission.TextBytes != size {
		t.Fatalf("digest = %+v", turn.Submission)
	}
	if recorder.WaitFor("end", 50*time.Millisecond) {
		t.Fatal("the turn ended before Codex reported its end")
	}
	close(waited)
	if !recorder.WaitFor("end", 2*time.Second) {
		t.Fatalf("calls = %v", recorder.Snapshot())
	}
	if got := recorder.Only().Terminal; got.Disposition != turnlog.Failed || got.NativeTerminal != "failed/usageLimitExceeded" || got.Error != "limit reached" {
		t.Fatalf("terminal = %+v", got)
	}
}

func TestWakeTerminalMapsEveryCodexStatus(t *testing.T) {
	for status, want := range map[string]turnlog.Disposition{"completed": turnlog.Completed, "failed": turnlog.Failed, "interrupted": turnlog.Cancelled} {
		inner := &fakeController{thread: codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}, startTurn: codex.Turn{ID: testTurn, Status: "inProgress"}}
		driver, recorder := recordingDriver(t, &waiterController{fakeController: inner, terminal: codex.Turn{ID: testTurn, Status: status}})
		driver.Execute(context.Background(), startRequest())
		if !recorder.WaitFor("end", 2*time.Second) {
			t.Fatalf("%s: calls = %v", status, recorder.Snapshot())
		}
		if got := recorder.Only().Terminal; got.Disposition != want || got.NativeTerminal != status {
			t.Fatalf("%s: %+v", status, got)
		}
	}
}

func TestWakeThatCodexDefinitelyRefusedIsRejectedWithTheCode(t *testing.T) {
	for _, tc := range []struct {
		name   string
		thread codex.Thread
		code   string
	}{
		{"busy", activeThread(testThread, testTurn), "native_busy"},
		{"read fails", codex.Thread{}, "native_not_executed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := &fakeController{thread: tc.thread}
			if tc.name == "read fails" {
				inner.readErr = errors.New("unreadable")
			}
			driver, recorder := recordingDriver(t, &waiterController{fakeController: inner})
			if response := driver.Execute(context.Background(), startRequest()); response.Outcome != "failed" || response.Code != tc.code {
				t.Fatalf("response = %+v", response)
			}
			if turn := recorder.Only(); turn.State != "rejected" || turn.Reason != tc.code {
				t.Fatalf("recorded = %+v calls=%v", turn, recorder.Snapshot())
			}
		})
	}
}

// An unknown receipt keeps the turn submitted with the fault; nothing is sent
// again, and the driver's replay answers without a second record.
func TestWakeWithAnUnknownReceiptStaysSubmittedWithItsFault(t *testing.T) {
	inner := &fakeController{
		thread:   codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}},
		startErr: &codex.ControllerError{Kind: codex.ErrorTransport, Method: "turn/start", Message: "connection reset", OutcomeUnknown: true},
	}
	driver, recorder := recordingDriver(t, &waiterController{fakeController: inner})
	response := driver.Execute(context.Background(), startRequest())
	if response.Outcome != "outcome_unknown" {
		t.Fatalf("response = %+v", response)
	}
	if replay := driver.Execute(context.Background(), startRequest()); replay != response {
		t.Fatalf("replay = %+v", replay)
	}
	turn := recorder.Only()
	if turn == nil || turn.State != "submitted" || turn.Message == "" || inner.startCalls != 1 {
		t.Fatalf("recorded = %+v starts=%d", turn, inner.startCalls)
	}
}

// A steer joins the running turn and ends with it; the lost transport is a
// lost connection, never a guessed outcome.
func TestSteerFollowsTheSharedTurnAndALostTransportIsConnectionLost(t *testing.T) {
	inner := successfulController()
	driver, recorder := recordingDriver(t, &waiterController{fakeController: inner,
		waitErr: &codex.ControllerError{Kind: codex.ErrorTransport, Method: "turn/completed", Message: "transport ended before terminal observation", OutcomeUnknown: true}})
	if response := driver.Execute(context.Background(), testRequest()); response.Outcome != "succeeded" {
		t.Fatalf("response = %+v", response)
	}
	if !recorder.WaitFor("end", 2*time.Second) {
		t.Fatalf("calls = %v", recorder.Snapshot())
	}
	turn := recorder.Only()
	if turn.NativeTurnID != testTurn || turn.Started || turn.Terminal.Disposition != turnlog.ConnectionLost {
		t.Fatalf("recorded = %+v / %+v", turn, turn.Terminal)
	}
}

// A lifetime that ends before Codex reports an end records nothing: the
// restart reconciliation decides, not a guess.
func TestEndedLifetimeRecordsNoTerminal(t *testing.T) {
	inner := &fakeController{thread: codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}, startTurn: codex.Turn{ID: testTurn, Status: "inProgress"}}
	driver := newTestDriver(t, &waiterController{fakeController: inner,
		waitErr: &codex.ControllerError{Kind: codex.ErrorTimeout, Method: "turn/completed", Message: "context canceled", OutcomeUnknown: true}})
	recorder := turnlogtest.NewFakeRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	driver.SetRecorder(recorder, ctx)
	cancel()
	driver.Execute(context.Background(), startRequest())
	if recorder.WaitFor("end", 100*time.Millisecond) {
		t.Fatalf("an ended lifetime recorded a terminal: %v", recorder.Snapshot())
	}
}

// A recording fault never changes the delivery.
func TestRecordingFailureDoesNotChangeTheDelivery(t *testing.T) {
	inner := &fakeController{thread: codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}, startTurn: codex.Turn{ID: testTurn, Status: "inProgress"}}
	driver, recorder := recordingDriver(t, &waiterController{fakeController: inner})
	recorder.SubmitErr = errors.New("store unavailable")
	if response := driver.Execute(context.Background(), startRequest()); response.Outcome != "succeeded" || inner.startCalls != 1 {
		t.Fatalf("response = %+v starts=%d", response, inner.startCalls)
	}
}

// A direct message is retried under one input ID until the thread is idle: a
// busy answer is not its final answer. A room delivery's busy answer still is.
func TestExecuteDirectDoesNotKeepABusyAnswer(t *testing.T) {
	inner := &fakeController{thread: activeThread(testThread, testTurn), startTurn: codex.Turn{ID: testTurn, Status: "inProgress"}}
	driver := newTestDriver(t, inner)
	request := startRequest()
	if response := driver.ExecuteDirect(context.Background(), request); response.Code != "native_busy" {
		t.Fatalf("%+v", response)
	}
	inner.mu.Lock()
	inner.thread = codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}
	inner.mu.Unlock()
	response := driver.ExecuteDirect(context.Background(), request)
	if response.Outcome != "succeeded" || response.ReceiptState != "turn_started" || inner.startCalls != 1 {
		t.Fatalf("%+v starts=%d", response, inner.startCalls)
	}
	// Once it ran, a repeat is a replay: the thread is not started twice.
	if again := driver.ExecuteDirect(context.Background(), request); again != response || inner.startCalls != 1 {
		t.Fatalf("%+v starts=%d", again, inner.startCalls)
	}
	// A room delivery keeps its busy answer.
	room := newTestDriver(t, &fakeController{thread: activeThread(testThread, testTurn)})
	first := room.Execute(context.Background(), request)
	if first.Code != "native_busy" || room.Execute(context.Background(), request) != first {
		t.Fatalf("%+v", first)
	}
}

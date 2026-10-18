package claudedriver

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog/turnlogtest"
)

type resultController struct {
	*fakeController
	started    chan struct{}
	result     claude.Result
	resultErr  error
	release    chan struct{}
	startedErr error
}

func (c *resultController) WaitStarted(ctx context.Context, id string) (claude.Receipt, error) {
	select {
	case <-c.started:
		return claude.Receipt{MessageID: id, State: "started"}, c.startedErr
	case <-ctx.Done():
		return claude.Receipt{}, ctx.Err()
	}
}

func (c *resultController) WaitResult(ctx context.Context, id string) (claude.Result, error) {
	select {
	case <-c.release:
		return c.result, c.resultErr
	case <-ctx.Done():
		return claude.Result{}, &claude.ControllerError{Kind: claude.ErrorTimeout, Message: ctx.Err().Error(), OutcomeUnknown: true}
	}
}

func queuedController(t *testing.T) *fakeController {
	t.Helper()
	command, err := CommandUUID(testSession, testInput)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeController{receipt: claude.Receipt{MessageID: command, SessionID: testSession, State: "queued"}}
}

func recordedDriver(t *testing.T, control Controller) (*Driver, *turnlogtest.FakeRecorder) {
	t.Helper()
	driver := newTestDriver(t, control)
	recorder := turnlogtest.NewFakeRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	driver.SetRecorder(recorder, ctx)
	return driver, recorder
}

// The stream's steady-state result consumer: a command is recorded before its
// native submission, admitted at the queued receipt, started when Claude
// starts it, and ended by its own result and lifecycle, keyed by command UUID.
func TestQueuedCommandIsFollowedToItsNativeResult(t *testing.T) {
	inner := queuedController(t)
	control := &resultController{fakeController: inner, started: make(chan struct{}), release: make(chan struct{}),
		result: claude.Result{Subtype: "success", TerminalReason: "completed", LifecycleState: "completed"}}
	driver, recorder := recordedDriver(t, control)
	recorder.OnSubmit = func() {
		inner.mu.Lock()
		defer inner.mu.Unlock()
		if inner.calls != 0 {
			t.Error("the record was written after the native submission")
		}
	}
	request := testRequest(t)
	if response := driver.Execute(context.Background(), request); response.Outcome != "succeeded" {
		t.Fatalf("response = %+v", response)
	}
	turn := recorder.Only()
	if turn == nil || turn.Submission.NativeKey != request.CommandUUID || turn.Submission.NativeInputID != testInput || turn.Submission.NativeSessionID != testSession || turn.Started {
		t.Fatalf("after admission = %+v", turn)
	}
	close(control.started)
	waitFor(t, func() bool { return recorder.Only().Started })
	close(control.release)
	if !recorder.WaitFor("end", 2*time.Second) {
		t.Fatalf("calls = %v", recorder.Snapshot())
	}
	if got := recorder.Only().Terminal; got.Disposition != turnlog.Completed || got.NativeTerminal != "success/completed/completed" {
		t.Fatalf("terminal = %+v", got)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestResultMappingCoversAbortFailureAndLostStream(t *testing.T) {
	for _, tc := range []struct {
		name      string
		result    claude.Result
		err       error
		want      turnlog.Disposition
		wantRaw   string
		wantError bool
	}{
		{"aborted tools", claude.Result{Subtype: "error_during_execution", TerminalReason: "aborted_tools", IsError: true, LifecycleState: "cancelled"}, nil, turnlog.Cancelled, "error_during_execution/aborted_tools/cancelled", false},
		{"api error", claude.Result{Subtype: "success", TerminalReason: "api_error", IsError: true, LifecycleState: "cancelled", Text: "Not logged in"}, nil, turnlog.Failed, "success/api_error/cancelled", false},
		{"unseen value", claude.Result{Subtype: "error_max_turns", TerminalReason: "max_turns", LifecycleState: "completed"}, nil, turnlog.Unmapped, "error_max_turns/max_turns/completed", false},
		{"stdout ended", claude.Result{}, &claude.ControllerError{Kind: claude.ErrorTransport, Message: "transport ended before correlated terminal result", OutcomeUnknown: true}, turnlog.ConnectionLost, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control := &resultController{fakeController: queuedController(t), started: make(chan struct{}), release: make(chan struct{}), result: tc.result, resultErr: tc.err}
			close(control.release)
			driver, recorder := recordedDriver(t, control)
			driver.Execute(context.Background(), testRequest(t))
			if !recorder.WaitFor("end", 2*time.Second) {
				t.Fatalf("calls = %v", recorder.Snapshot())
			}
			got := recorder.Only().Terminal
			if got.Disposition != tc.want || got.NativeTerminal != tc.wantRaw || (got.Error != "") != tc.wantError {
				t.Fatalf("terminal = %+v", got)
			}
		})
	}
}

func TestClaudeRefusalIsRejectedAndUnknownReceiptStaysSubmitted(t *testing.T) {
	refused := &fakeController{err: &claude.ControllerError{Kind: claude.ErrorProtocol, Operation: "submit", Message: "a model change is in progress", DefiniteNoEffect: true}}
	driver, recorder := recordedDriver(t, refused)
	if response := driver.Execute(context.Background(), testRequest(t)); response.Code != "native_not_executed" {
		t.Fatalf("response = %+v", response)
	}
	if turn := recorder.Only(); turn.State != "rejected" || turn.Reason != "native_not_executed" {
		t.Fatalf("refused = %+v", turn)
	}
	unknown := &fakeController{err: &claude.ControllerError{Kind: claude.ErrorTransport, Operation: "submit", Message: "prompt write failed", OutcomeUnknown: true}}
	driver, recorder = recordedDriver(t, unknown)
	if response := driver.Execute(context.Background(), testRequest(t)); response.Outcome != "outcome_unknown" {
		t.Fatalf("response = %+v", response)
	}
	if turn := recorder.Only(); turn.State != "submitted" || turn.Message == "" {
		t.Fatalf("unknown = %+v", turn)
	}
}

func TestClaudeRecordingFailureDoesNotChangeTheDelivery(t *testing.T) {
	inner := queuedController(t)
	driver, recorder := recordedDriver(t, inner)
	recorder.SubmitErr = errors.New("store unavailable")
	if response := driver.Execute(context.Background(), testRequest(t)); response.Outcome != "succeeded" || inner.calls != 1 {
		t.Fatalf("response = %+v calls=%d", response, inner.calls)
	}
}

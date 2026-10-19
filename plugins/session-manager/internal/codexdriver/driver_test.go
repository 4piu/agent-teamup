package codexdriver

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

const (
	testBinding = "bnd_0123456789abcdef0123456789abcdef"
	testThread  = "123e4567-e89b-12d3-a456-426614174000"
	testTurn    = "223e4567-e89b-12d3-a456-426614174000"
	testInput   = "inp_00000000000000000000000000"
)

type fakeController struct {
	mu sync.Mutex

	readCalls, steerCalls, startCalls  int
	readThread, steerThread, steerTurn string
	correlation, text                  string
	includeTurns                       bool
	thread                             codex.Thread
	readErr, steerErr                  error
	receipt                            codex.SteerReceipt
	startTurn                          codex.Turn
	startErr                           error
	entered                            chan struct{}
	release                            chan struct{}
}

func (control *fakeController) Read(ctx context.Context, threadID string, includeTurns bool) (codex.Thread, error) {
	control.mu.Lock()
	control.readCalls++
	control.readThread, control.includeTurns = threadID, includeTurns
	thread, err := control.thread, control.readErr
	control.mu.Unlock()
	return thread, err
}

func (control *fakeController) Steer(ctx context.Context, threadID, turnID, correlation, text string) (codex.SteerReceipt, error) {
	control.mu.Lock()
	control.steerCalls++
	control.steerThread, control.steerTurn = threadID, turnID
	control.correlation, control.text = correlation, text
	receipt, err, entered, release := control.receipt, control.steerErr, control.entered, control.release
	control.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return codex.SteerReceipt{}, &codex.ControllerError{Kind: codex.ErrorTimeout, OutcomeUnknown: true}
		}
	}
	return receipt, err
}

func (control *fakeController) StartTurn(ctx context.Context, threadID, correlation, text string) (codex.Turn, error) {
	control.mu.Lock()
	control.startCalls++
	control.steerThread = threadID
	control.correlation, control.text = correlation, text
	turn, err, entered, release := control.startTurn, control.startErr, control.entered, control.release
	control.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return codex.Turn{}, &codex.ControllerError{Kind: codex.ErrorTimeout, OutcomeUnknown: true}
		}
	}
	return turn, err
}

func TestExecuteReadsExactActiveTurnAndSteers(t *testing.T) {
	control := successfulController()
	driver := newTestDriver(t, control)
	request := testRequest()
	response := driver.Execute(context.Background(), request)
	if response.Outcome != "succeeded" || response.ReceiptState != "steered" || response.ActiveTurnID != testTurn || response.Code != "" {
		t.Fatalf("response = %+v", response)
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.readCalls != 1 || control.steerCalls != 1 || control.readThread != testThread || !control.includeTurns ||
		control.steerThread != testThread || control.steerTurn != testTurn || control.correlation != testInput || control.text != request.Text {
		t.Fatalf("controller = %+v", control)
	}
}

func TestWholeInputRouteAfterDefiniteFailureKeepsEachReceipt(t *testing.T) {
	control := &fakeController{thread: codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}, startTurn: codex.Turn{ID: testTurn, Status: "inProgress"}}
	driver := newTestDriver(t, control)
	request := testRequest()
	steer := driver.Execute(context.Background(), request)
	if steer.Outcome != "failed" || steer.Code != "native_not_active" {
		t.Fatalf("steer=%+v", steer)
	}
	startRequest := request
	startRequest.MethodID = StartTurnMethodID
	started := driver.Execute(context.Background(), startRequest)
	if started.Outcome != "succeeded" {
		t.Fatalf("start=%+v", started)
	}
	if replay := driver.Execute(context.Background(), request); replay != steer {
		t.Fatalf("original failed receipt changed: %+v", replay)
	}
	if replay := driver.Execute(context.Background(), startRequest); replay != started {
		t.Fatalf("start receipt changed: %+v", replay)
	}
	if control.steerCalls != 0 || control.startCalls != 1 {
		t.Fatalf("calls steer/start=%d/%d", control.steerCalls, control.startCalls)
	}
}

func TestWholeInputUnknownStopsAnotherNativeRoute(t *testing.T) {
	control := successfulController()
	control.steerErr = errors.New("receipt lost after write")
	driver := newTestDriver(t, control)
	request := testRequest()
	first := driver.Execute(context.Background(), request)
	request.MethodID = StartTurnMethodID
	next := driver.Execute(context.Background(), request)
	if first.Outcome != "outcome_unknown" || next.Outcome != "outcome_unknown" || control.startCalls != 0 || control.steerCalls != 1 {
		t.Fatalf("first=%+v next=%+v calls=%d/%d", first, next, control.steerCalls, control.startCalls)
	}
}

func TestNativeActivityEvidenceDoesNotSubmitInput(t *testing.T) {
	control := successfulController()
	driver := newTestDriver(t, control)
	request := testRequest()
	request.MethodID, request.InputID, request.Text = StatusMethodID, "", ""
	busy := driver.Execute(context.Background(), request)
	if busy.Status != "busy" || busy.ActiveTurnID != testTurn || busy.ObservedAt == "" {
		t.Fatalf("busy=%+v", busy)
	}
	control.thread = codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}
	idle := driver.Execute(context.Background(), request)
	if idle.Status != "idle" || idle.ObservedAt == "" {
		t.Fatalf("idle=%+v", idle)
	}
	control.readErr = errors.New("native read unavailable")
	unknown := driver.Execute(context.Background(), request)
	if unknown.Status != "unknown" || unknown.ObservedAt != "" || control.steerCalls != 0 || control.startCalls != 0 {
		t.Fatalf("unknown=%+v", unknown)
	}
}

func TestExecuteValidatesImmutableRequestBeforeRead(t *testing.T) {
	control := successfulController()
	driver := newTestDriver(t, control)
	valid := testRequest()
	for name, mutate := range map[string]func(*Request){
		"version":    func(request *Request) { request.Version++ },
		"method":     func(request *Request) { request.MethodID = "codex/unknown" },
		"binding":    func(request *Request) { request.BindingID = "bnd_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" },
		"thread":     func(request *Request) { request.NativeThreadID = "not-a-thread" },
		"delivery":   func(request *Request) { request.InputID = "del_bad" },
		"empty text": func(request *Request) { request.Text = "" },
		"nul text":   func(request *Request) { request.Text = "bad\x00text" },
	} {
		t.Run(name, func(t *testing.T) {
			request := valid
			mutate(&request)
			response := driver.Execute(context.Background(), request)
			if response.Outcome != "failed" || response.Code != "invalid_request" {
				t.Fatalf("response = %+v", response)
			}
		})
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.readCalls != 0 || control.steerCalls != 0 {
		t.Fatalf("read calls = %d, steer calls = %d", control.readCalls, control.steerCalls)
	}
}

func TestExecuteRejectsAbsentOrAmbiguousActiveTurnBeforeSteer(t *testing.T) {
	tests := []struct {
		name   string
		thread codex.Thread
	}{
		{name: "wrong thread", thread: activeThread("323e4567-e89b-12d3-a456-426614174000", testTurn)},
		{name: "idle", thread: codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}},
		{name: "absent", thread: activeThread(testThread, "")},
		{name: "ambiguous", thread: codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "active"}, Turns: []codex.Turn{
			{ID: testTurn, Status: "inProgress"},
			{ID: "323e4567-e89b-12d3-a456-426614174000", Status: "inProgress"},
		}}},
		{name: "invalid turn", thread: activeThread(testThread, "not-a-turn")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			control := successfulController()
			control.thread = test.thread
			response := newTestDriver(t, control).Execute(context.Background(), testRequest())
			if response.Outcome != "failed" || response.Code != "native_not_active" || response.ActiveTurnID != "" {
				t.Fatalf("response = %+v", response)
			}
			control.mu.Lock()
			defer control.mu.Unlock()
			if control.steerCalls != 0 {
				t.Fatalf("steer calls = %d", control.steerCalls)
			}
		})
	}
}

func TestExecuteSteerRejectsAReplacementActiveTurn(t *testing.T) {
	control := successfulController()
	request := testRequest()
	request.ExpectedTurnID = "323e4567-e89b-12d3-a456-426614174000"
	response := newTestDriver(t, control).Execute(context.Background(), request)
	if response.Outcome != "failed" || response.Code != "native_not_active" || control.steerCalls != 0 {
		t.Fatalf("response=%+v steerCalls=%d", response, control.steerCalls)
	}
}

func TestExecuteClassifiesControllerBoundariesAndReceipt(t *testing.T) {
	tests := []struct {
		name       string
		readErr    error
		steerErr   error
		receipt    codex.SteerReceipt
		outcome    string
		code       string
		steerCalls int
	}{
		{name: "definite read", readErr: &codex.ControllerError{Kind: codex.ErrorTransport, DefiniteNoEffect: true}, outcome: "failed", code: "native_not_executed"},
		{name: "failed read", readErr: errors.New("closed"), outcome: "failed", code: "native_not_executed"},
		{name: "definite steer", steerErr: &codex.ControllerError{Kind: codex.ErrorRPC, DefiniteNoEffect: true}, outcome: "failed", code: "native_not_executed", steerCalls: 1},
		{name: "uncertain steer", steerErr: errors.New("closed"), outcome: "outcome_unknown", code: "native_outcome_unknown", steerCalls: 1},
		{name: "wrong thread receipt", receipt: codex.SteerReceipt{ThreadID: "323e4567-e89b-12d3-a456-426614174000", TurnID: testTurn}, outcome: "outcome_unknown", code: "invalid_native_receipt", steerCalls: 1},
		{name: "wrong turn receipt", receipt: codex.SteerReceipt{ThreadID: testThread, TurnID: "323e4567-e89b-12d3-a456-426614174000"}, outcome: "outcome_unknown", code: "invalid_native_receipt", steerCalls: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			control := successfulController()
			control.readErr, control.steerErr = test.readErr, test.steerErr
			if test.receipt != (codex.SteerReceipt{}) {
				control.receipt = test.receipt
			}
			response := newTestDriver(t, control).Execute(context.Background(), testRequest())
			if response.Outcome != test.outcome || response.Code != test.code || response.ActiveTurnID != "" {
				t.Fatalf("response = %+v", response)
			}
			control.mu.Lock()
			defer control.mu.Unlock()
			if control.steerCalls != test.steerCalls {
				t.Fatalf("steer calls = %d, want %d", control.steerCalls, test.steerCalls)
			}
		})
	}
}

func TestExecuteReplaysAndRejectsDeliveryConflict(t *testing.T) {
	control := successfulController()
	driver := newTestDriver(t, control)
	request := testRequest()
	first := driver.Execute(context.Background(), request)
	second := driver.Execute(context.Background(), request)
	conflicting := request
	conflicting.Text = "different"
	conflict := driver.Execute(context.Background(), conflicting)
	control.mu.Lock()
	defer control.mu.Unlock()
	if first.Outcome != "succeeded" || second != first || conflict.Outcome != "failed" || conflict.Code != "delivery_conflict" ||
		control.readCalls != 1 || control.steerCalls != 1 {
		t.Fatalf("first=%+v second=%+v conflict=%+v calls=%d/%d", first, second, conflict, control.readCalls, control.steerCalls)
	}
}

func TestConcurrentReplayCoalescesAndWaitMayCancel(t *testing.T) {
	control := successfulController()
	control.entered, control.release = make(chan struct{}, 1), make(chan struct{})
	driver := newTestDriver(t, control)
	request := testRequest()
	first := make(chan Response, 1)
	go func() { first <- driver.Execute(context.Background(), request) }()
	<-control.entered

	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	waited := driver.Execute(ctx, request)
	if waited.Outcome != "outcome_unknown" || waited.Code != "driver_wait_interrupted" {
		t.Fatalf("waited = %+v", waited)
	}
	close(control.release)
	completed := <-first
	replayed := driver.Execute(context.Background(), request)
	control.mu.Lock()
	defer control.mu.Unlock()
	if completed.Outcome != "succeeded" || replayed != completed || control.readCalls != 1 || control.steerCalls != 1 {
		t.Fatalf("completed=%+v replayed=%+v calls=%d/%d", completed, replayed, control.readCalls, control.steerCalls)
	}
}

func TestStartTurnUsesExactIdleBindingAndDeliveryCorrelation(t *testing.T) {
	control := &fakeController{
		thread:    codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}},
		startTurn: codex.Turn{ID: testTurn, Status: "inProgress"},
	}
	request := testRequest()
	request.MethodID, request.Text = StartTurnMethodID, "Start new work."
	driver := newTestDriver(t, control)
	response := driver.Execute(context.Background(), request)
	if response.Outcome != "succeeded" || response.ReceiptState != "turn_started" || response.ActiveTurnID != testTurn || response.NativeThreadID != testThread {
		t.Fatalf("response = %+v", response)
	}
	conflicting := request
	conflicting.MethodID = SteerMethodID
	conflict := driver.Execute(context.Background(), conflicting)
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.readCalls != 1 || control.startCalls != 1 || control.steerCalls != 0 || control.readThread != testThread ||
		control.steerThread != testThread || control.correlation != testInput || control.text != request.Text ||
		conflict.Outcome != "outcome_unknown" || conflict.Code != "input_already_submitted" {
		t.Fatalf("controller=%+v conflict=%+v", control, conflict)
	}
}

func TestStartTurnRejectsBusyBeforeEffectAndNativeBusyRace(t *testing.T) {
	for _, test := range []struct {
		name      string
		thread    codex.Thread
		startErr  error
		startCall int
		code      string
	}{
		{name: "observed active", thread: activeThread(testThread, testTurn), code: "native_busy"},
		{name: "wrong thread", thread: codex.Thread{ID: "323e4567-e89b-12d3-a456-426614174000", Status: codex.ThreadStatus{Type: "idle"}}, code: "native_not_executed"},
		{name: "busy race", thread: codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}, startErr: &codex.ControllerError{Kind: codex.ErrorRPC, Method: "turn/start", Message: "thread already has an active turn", DefiniteNoEffect: true}, startCall: 1, code: "native_busy"},
	} {
		t.Run(test.name, func(t *testing.T) {
			control := &fakeController{thread: test.thread, startErr: test.startErr}
			request := testRequest()
			request.MethodID = StartTurnMethodID
			response := newTestDriver(t, control).Execute(context.Background(), request)
			if response.Outcome != "failed" || response.Code != test.code || control.startCalls != test.startCall {
				t.Fatalf("response=%+v start calls=%d", response, control.startCalls)
			}
		})
	}
}

func TestStartTurnUnknownReceiptIsNeverReissued(t *testing.T) {
	for _, test := range []struct {
		name     string
		turn     codex.Turn
		startErr error
		code     string
	}{
		{name: "lost response", startErr: &codex.ControllerError{Kind: codex.ErrorTransport, Method: "turn/start", OutcomeUnknown: true}, code: "native_outcome_unknown"},
		{name: "invalid turn", turn: codex.Turn{ID: "bad", Status: "inProgress"}, code: "invalid_native_receipt"},
	} {
		t.Run(test.name, func(t *testing.T) {
			control := &fakeController{thread: codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}}, startTurn: test.turn, startErr: test.startErr}
			request := testRequest()
			request.MethodID = StartTurnMethodID
			driver := newTestDriver(t, control)
			first := driver.Execute(context.Background(), request)
			second := driver.Execute(context.Background(), request)
			if first.Outcome != "outcome_unknown" || first.Code != test.code || second != first || control.startCalls != 1 {
				t.Fatalf("first=%+v second=%+v start calls=%d", first, second, control.startCalls)
			}
		})
	}
}

func TestStartTurnConcurrentReplayCoalesces(t *testing.T) {
	control := &fakeController{
		thread:    codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}},
		startTurn: codex.Turn{ID: testTurn, Status: "inProgress"},
		entered:   make(chan struct{}, 1), release: make(chan struct{}),
	}
	request := testRequest()
	request.MethodID = StartTurnMethodID
	driver := newTestDriver(t, control)
	first := make(chan Response, 1)
	go func() { first <- driver.Execute(context.Background(), request) }()
	<-control.entered
	second := make(chan Response, 1)
	go func() { second <- driver.Execute(context.Background(), request) }()
	close(control.release)
	a, b := <-first, <-second
	if a.Outcome != "succeeded" || b != a || control.startCalls != 1 {
		t.Fatalf("first=%+v second=%+v start calls=%d", a, b, control.startCalls)
	}
}

func TestStartTurnCancelledWhileNativeCallInFlightIsUnknown(t *testing.T) {
	control := &fakeController{
		thread:    codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "idle"}},
		startTurn: codex.Turn{ID: testTurn, Status: "inProgress"},
		entered:   make(chan struct{}, 1), release: make(chan struct{}),
	}
	request := testRequest()
	request.MethodID = StartTurnMethodID
	driver := newTestDriver(t, control)
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan Response, 1)
	go func() { finished <- driver.Execute(ctx, request) }()
	<-control.entered
	cancel()
	response := <-finished
	if response.Outcome != "outcome_unknown" || response.Code != "native_outcome_unknown" {
		t.Fatalf("cancelled in-flight response=%+v", response)
	}
	if replay := driver.Execute(context.Background(), request); replay != response || control.startCalls != 1 {
		t.Fatalf("replay=%+v start calls=%d", replay, control.startCalls)
	}
}

func newTestDriver(t *testing.T, control Controller) *Driver {
	t.Helper()
	driver, err := New(testBinding, control)
	if err != nil {
		t.Fatal(err)
	}
	return driver
}

func successfulController() *fakeController {
	return &fakeController{
		thread:  activeThread(testThread, testTurn),
		receipt: codex.SteerReceipt{ThreadID: testThread, TurnID: testTurn},
	}
}

func activeThread(threadID, turnID string) codex.Thread {
	thread := codex.Thread{ID: threadID, Status: codex.ThreadStatus{Type: "active"}}
	if turnID != "" {
		thread.Turns = []codex.Turn{{ID: turnID, Status: "inProgress"}}
	}
	return thread
}

func testRequest() Request {
	return Request{Version: ProtocolVersion, MethodID: SteerMethodID, BindingID: testBinding, NativeThreadID: testThread,
		InputID: testInput, Text: "Steer this active turn."}
}

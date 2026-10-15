package claudedriver

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

const (
	testBinding = "bnd_0123456789abcdef0123456789abcdef"
	testSession = "123e4567-e89b-12d3-a456-426614174000"
	testInput   = "inp_00000000000000000000000000"
)

type fakeController struct {
	mu       sync.Mutex
	activity string
	runtime  claude.Runtime
	calls    int
	receipt  claude.Receipt
	err      error
	entered  chan struct{}
	release  chan struct{}
}

func (control *fakeController) Submit(ctx context.Context, _, _ string) (claude.Receipt, error) {
	control.mu.Lock()
	control.calls++
	entered, release := control.entered, control.release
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
			return claude.Receipt{}, &claude.ControllerError{Kind: claude.ErrorTimeout, OutcomeUnknown: true}
		}
	}
	return control.receipt, control.err
}

func TestCommandUUIDIsStableAndDomainSeparated(t *testing.T) {
	got, err := CommandUUID(testSession, testInput)
	if err != nil {
		t.Fatal(err)
	}
	const want = "e643265a-95d9-53e8-8454-5f03168e2125"
	if got != want {
		t.Fatalf("CommandUUID = %q, want %q", got, want)
	}
	other, err := CommandUUID(testSession, "inp_00000000000000000000000004")
	if err != nil || other == got {
		t.Fatalf("other CommandUUID = %q, %v", other, err)
	}
	if _, err = CommandUUID(testSession, "inp_bad"); err == nil {
		t.Fatal("invalid delivery ID accepted")
	}
}

func TestExecuteRequiresExactBindingSessionAndDerivedCommand(t *testing.T) {
	control := &fakeController{}
	driver := newTestDriver(t, control)
	valid := testRequest(t)
	for name, mutate := range map[string]func(*Request){
		"version":  func(request *Request) { request.Version++ },
		"binding":  func(request *Request) { request.BindingID = "bnd_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" },
		"session":  func(request *Request) { request.NativeSessionID = "223e4567-e89b-12d3-a456-426614174000" },
		"delivery": func(request *Request) { request.InputID = "inp_bad" },
		"command":  func(request *Request) { request.CommandUUID = "223e4567-e89b-12d3-a456-426614174000" },
		"text":     func(request *Request) { request.Text = "" },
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
	calls := control.calls
	control.mu.Unlock()
	if calls != 0 {
		t.Fatalf("native calls = %d", calls)
	}
}

func TestExecuteMapsExactQueuedReceipt(t *testing.T) {
	request := testRequest(t)
	control := &fakeController{receipt: claude.Receipt{MessageID: request.CommandUUID, SessionID: testSession, State: "queued"}}
	driver := newTestDriver(t, control)
	response := driver.Execute(context.Background(), request)
	if response.Outcome != "succeeded" || response.ReceiptState != "queued" || response.Code != "" {
		t.Fatalf("response = %+v", response)
	}

	replayed := driver.Execute(context.Background(), request)
	control.mu.Lock()
	calls := control.calls
	control.mu.Unlock()
	if replayed != response || calls != 1 {
		t.Fatalf("replayed = %+v, calls = %d", replayed, calls)
	}

	conflict := request
	conflict.Text = "changed"
	conflicted := driver.Execute(context.Background(), conflict)
	if conflicted.Outcome != "failed" || conflicted.Code != "delivery_conflict" || calls != 1 {
		t.Fatalf("conflict = %+v, calls = %d", conflicted, calls)
	}
}

func TestExecuteCoalescesConcurrentDuplicate(t *testing.T) {
	request := testRequest(t)
	control := &fakeController{
		receipt: claude.Receipt{MessageID: request.CommandUUID, SessionID: testSession, State: "queued"},
		entered: make(chan struct{}, 1), release: make(chan struct{}),
	}
	driver := newTestDriver(t, control)
	first := make(chan Response, 1)
	second := make(chan Response, 1)
	go func() { first <- driver.Execute(context.Background(), request) }()
	<-control.entered
	go func() { second <- driver.Execute(context.Background(), request) }()
	close(control.release)
	firstResponse, secondResponse := <-first, <-second
	control.mu.Lock()
	calls := control.calls
	control.mu.Unlock()
	if firstResponse.Outcome != "succeeded" || secondResponse != firstResponse || calls != 1 {
		t.Fatalf("first = %+v, second = %+v, calls = %d", firstResponse, secondResponse, calls)
	}
}

func TestExecuteClassifiesNativeFailureBoundaries(t *testing.T) {
	request := testRequest(t)
	tests := []struct {
		name    string
		receipt claude.Receipt
		err     error
		outcome string
		code    string
	}{
		{name: "definite no effect", err: &claude.ControllerError{Kind: claude.ErrorTransport, DefiniteNoEffect: true}, outcome: "failed", code: "native_not_executed"},
		{name: "unknown native", err: &claude.ControllerError{Kind: claude.ErrorTransport, OutcomeUnknown: true}, outcome: "outcome_unknown", code: "native_outcome_unknown"},
		{name: "untyped native", err: errors.New("closed"), outcome: "outcome_unknown", code: "native_outcome_unknown"},
		{name: "wrong receipt", receipt: claude.Receipt{MessageID: request.CommandUUID, SessionID: testSession, State: "started"}, outcome: "outcome_unknown", code: "invalid_native_receipt"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			control := &fakeController{receipt: test.receipt, err: test.err}
			driver := newTestDriver(t, control)
			response := driver.Execute(context.Background(), request)
			if response.Outcome != test.outcome || response.Code != test.code {
				t.Fatalf("response = %+v", response)
			}
		})
	}
}

func TestDuplicateWaitCancellationDoesNotStartASecondEffect(t *testing.T) {
	request := testRequest(t)
	control := &fakeController{
		receipt: claude.Receipt{MessageID: request.CommandUUID, SessionID: testSession, State: "queued"},
		entered: make(chan struct{}, 1), release: make(chan struct{}),
	}
	driver := newTestDriver(t, control)
	first := make(chan Response, 1)
	go func() { first <- driver.Execute(context.Background(), request) }()
	<-control.entered

	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	waited := driver.Execute(ctx, request)
	if waited.Outcome != "outcome_unknown" || waited.Code != "driver_wait_interrupted" {
		t.Fatalf("wait response = %+v", waited)
	}
	close(control.release)
	if completed := <-first; completed.Outcome != "succeeded" {
		t.Fatalf("first response = %+v", completed)
	}
	control.mu.Lock()
	calls := control.calls
	control.mu.Unlock()
	if calls != 1 {
		t.Fatalf("native calls = %d", calls)
	}
}

func (control *fakeController) Activity() string {
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.activity == "" {
		return claude.ActivityUnknown
	}
	return control.activity
}

func (control *fakeController) Runtime() claude.Runtime {
	control.mu.Lock()
	defer control.mu.Unlock()
	return control.runtime
}

func newTestDriver(t *testing.T, control Controller) *Driver {
	t.Helper()
	driver, err := New(testBinding, testSession, control)
	if err != nil {
		t.Fatal(err)
	}
	return driver
}

func testRequest(t *testing.T) Request {
	t.Helper()
	command, err := CommandUUID(testSession, testInput)
	if err != nil {
		t.Fatal(err)
	}
	return Request{Version: ProtocolVersion, BindingID: testBinding, NativeSessionID: testSession,
		InputID: testInput, CommandUUID: command, Text: "Do the work."}
}

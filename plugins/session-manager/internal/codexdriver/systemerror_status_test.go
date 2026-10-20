package codexdriver

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

// A turn that fails (Codex 0.162.1: failed/serverOverloaded, "Selected model is
// at capacity") leaves the thread's native status at systemError until the next
// turn starts. The native turn/start accepts a new turn from that status (see
// the evidence record), so a later mailbox wake, or a direct message, must be
// able to start one. These tests pin that the driver reports and accepts it.
func systemErrorAfterFailedTurn() codex.Thread {
	return codex.Thread{ID: testThread, Status: codex.ThreadStatus{Type: "systemError"},
		Turns: []codex.Turn{{ID: testTurn, Status: "failed"}}}
}

func failedTurnWithKind(kind string) codex.Turn {
	turn := codex.Turn{ID: testTurn, Status: "failed"}
	if kind != "" {
		turn.Error = []byte(`{"message":"Selected model is at capacity.","codexErrorInfo":"` + kind + `"}`)
	}
	return turn
}

// C-1: a thread at systemError reports failed with the last failed turn's kind, never idle.
func TestSystemErrorThreadAfterAFailedTurnReportsFailedWithTheKind(t *testing.T) {
	request := testRequest()
	request.MethodID, request.InputID, request.Text = StatusMethodID, "", ""
	for _, test := range []struct{ name, kind string }{
		{"a plain kind", "serverOverloaded"}, {"a kind that is an object", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			thread := systemErrorAfterFailedTurn()
			thread.Turns = []codex.Turn{{ID: "423e4567-e89b-12d3-a456-426614174000", Status: "completed"}, failedTurnWithKind(test.kind)}
			if test.kind == "" {
				thread.Turns[1].Error = []byte(`{"message":"x","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":502}}}`)
			}
			response := newTestDriver(t, &fakeController{thread: thread}).Execute(context.Background(), request)
			want := test.kind
			if want == "" {
				want = "httpConnectionFailed"
			}
			if response.Outcome != "succeeded" || response.Status != "failed" || response.FailedTurnID != testTurn || response.Code != want || response.ObservedAt == "" || response.Summary != "" {
				t.Fatalf("status of a failed thread = %+v, want failed/%s/%s", response, testTurn, want)
			}
		})
	}
}

func TestSystemErrorThreadWithoutAFailedTurnOrAKindStaysFailedWithEmptyFields(t *testing.T) {
	request := testRequest()
	request.MethodID, request.InputID, request.Text = StatusMethodID, "", ""
	for name, thread := range map[string]codex.Thread{
		"no turns":     {ID: testThread, Status: codex.ThreadStatus{Type: "systemError"}},
		"no kind":      {ID: testThread, Status: codex.ThreadStatus{Type: "systemError"}, Turns: []codex.Turn{{ID: testTurn, Status: "failed"}}},
		"only a retry": {ID: testThread, Status: codex.ThreadStatus{Type: "systemError"}, Turns: []codex.Turn{{ID: testTurn, Status: "interrupted"}}},
	} {
		response := newTestDriver(t, &fakeController{thread: thread}).Execute(context.Background(), request)
		wantID := ""
		if name == "no kind" {
			wantID = testTurn
		}
		if response.Status != "failed" || response.FailedTurnID != wantID || response.Code != "" {
			t.Fatalf("%s: %+v", name, response)
		}
	}
}

// A systemError thread with a turn in progress is not provably failed: it stays unknown, and idle is never reported.
func TestSystemErrorThreadWithAnActiveTurnIsNotReportedFailedOrIdle(t *testing.T) {
	thread := systemErrorAfterFailedTurn()
	thread.Turns = append(thread.Turns, codex.Turn{ID: "523e4567-e89b-12d3-a456-426614174000", Status: "inProgress"})
	request := testRequest()
	request.MethodID, request.InputID, request.Text = StatusMethodID, "", ""
	response := newTestDriver(t, &fakeController{thread: thread}).Execute(context.Background(), request)
	if response.Status != "unknown" || response.FailedTurnID != "" {
		t.Fatalf("%+v", response)
	}
}

// C-2: active and notLoaded threads still refuse a start before any native call.
func TestStartTurnStillRefusesActiveAndNotLoadedThreads(t *testing.T) {
	for _, thread := range []codex.Thread{
		activeThread(testThread, testTurn),
		{ID: testThread, Status: codex.ThreadStatus{Type: "notLoaded"}},
		{ID: testThread, Status: codex.ThreadStatus{Type: "systemError"}, Turns: []codex.Turn{{ID: testTurn, Status: "inProgress"}}},
	} {
		control := &fakeController{thread: thread}
		request := testRequest()
		request.MethodID = StartTurnMethodID
		response := newTestDriver(t, control).Execute(context.Background(), request)
		if response.Outcome != "failed" || response.Code != "native_busy" || control.startCalls != 0 {
			t.Fatalf("%s: %+v start calls=%d", thread.Status.Type, response, control.startCalls)
		}
	}
}

func TestSystemErrorThreadAfterAFailedTurnAcceptsALaterStartTurn(t *testing.T) {
	control := &fakeController{thread: systemErrorAfterFailedTurn(), startTurn: codex.Turn{ID: "323e4567-e89b-12d3-a456-426614174000", Status: "inProgress"}}
	request := testRequest()
	request.MethodID, request.Text = StartTurnMethodID, "Teamup: 1 unread. Read inbox."
	response := newTestDriver(t, control).Execute(context.Background(), request)
	control.mu.Lock()
	defer control.mu.Unlock()
	if response.Outcome != "succeeded" || control.startCalls != 1 {
		t.Fatalf("the later wake did not start a turn: outcome=%q code=%q summary=%q start calls=%d", response.Outcome, response.Code, response.Summary, control.startCalls)
	}
}

// C-1: the kind of every Codex 0.162.1 failure reaches the status response, for a plain name and for an object.
func TestEveryFailureKindReachesTheStatusResponse(t *testing.T) {
	request := testRequest()
	request.MethodID, request.InputID, request.Text = StatusMethodID, "", ""
	for _, kind := range []string{"contextWindowExceeded", "sessionBudgetExceeded", "usageLimitExceeded", "rateLimitExceeded", "flexUnavailable",
		"serverOverloaded", "cyberPolicy", "misalignmentPolicyViolation", "tooManyDenials", "internalServerError", "unauthorized", "badRequest",
		"threadRollbackFailed", "sandboxError", "other"} {
		thread := systemErrorAfterFailedTurn()
		thread.Turns = []codex.Turn{failedTurnWithKind(kind)}
		if response := newTestDriver(t, &fakeController{thread: thread}).Execute(context.Background(), request); response.Status != "failed" || response.Code != kind {
			t.Fatalf("%s: %+v", kind, response)
		}
	}
	for _, kind := range []string{"httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts", "activeTurnNotSteerable"} {
		thread := systemErrorAfterFailedTurn()
		thread.Turns = []codex.Turn{{ID: testTurn, Status: "failed", Error: []byte(`{"message":"m","codexErrorInfo":{"` + kind + `":{}}}`)}}
		if response := newTestDriver(t, &fakeController{thread: thread}).Execute(context.Background(), request); response.Status != "failed" || response.Code != kind {
			t.Fatalf("%s: %+v", kind, response)
		}
	}
}

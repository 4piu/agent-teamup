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

func TestSystemErrorThreadAfterAFailedTurnReportsIdleForLaterWakes(t *testing.T) {
	control := &fakeController{thread: systemErrorAfterFailedTurn()}
	request := testRequest()
	request.MethodID, request.InputID, request.Text = StatusMethodID, "", ""
	response := newTestDriver(t, control).Execute(context.Background(), request)
	// "unknown" here is what keeps every later wake deferred forever: the wake
	// loop and the direct-message path both act only on "idle" or an exact busy turn.
	if response.Outcome != "succeeded" || response.Status != "idle" || response.ObservedAt == "" {
		t.Fatalf("a thread whose last turn failed reports %q (outcome %q), not idle: %+v", response.Status, response.Outcome, response)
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

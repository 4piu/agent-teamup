package copilotbridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog/turnlogtest"
)

const recordedBinding = "bnd_0123456789abcdef0123456789abcdef"

func recordedBridge(controller PromptController) (*Bridge, *turnlogtest.FakeRecorder) {
	recorder := turnlogtest.NewFakeRecorder()
	bridge := &Bridge{sessionID: bridgeSessionID, controller: controller, deliveries: make(map[string]*deliveryExecution), holdInput: &drainReceiptWriter{}}
	bridge.SetRecorder(recorder, recordedBinding)
	return bridge, recorder
}

func settle(t *testing.T, bridge *Bridge, input, text string) streamFrame {
	t.Helper()
	execution := &deliveryExecution{done: make(chan struct{})}
	bridge.deliveries[input] = execution
	return bridge.settleDelivery(context.Background(), streamFrame{ID: 1, InputID: input, Text: text}, execution, true)
}

// Copilot returns the terminal in-line, so the one record is written before
// the prompt and ended by its result: end_turn is completed unless Teamup
// itself asked for the cancel, and then it is cancelled or timed out.
func TestWakeRecordIsWrittenBeforeThePromptAndEndedByItsResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result acp.PromptResult
		want   turnlog.Disposition
		raw    string
		calls  []string
	}{
		{"end_turn", acp.PromptResult{SessionID: bridgeSessionID, StopReason: "end_turn"}, turnlog.Completed, "end_turn", []string{"submit", "start", "end"}},
		{"end_turn after a Teamup cancel", acp.PromptResult{SessionID: bridgeSessionID, StopReason: "end_turn", CancelRequested: "explicit"}, turnlog.Cancelled, "end_turn", []string{"submit", "start", "controlturn:cancel", "end"}},
		{"end_turn after the deadline cancel", acp.PromptResult{SessionID: bridgeSessionID, StopReason: "end_turn", CancelRequested: "deadline"}, turnlog.TimedOut, "end_turn", []string{"submit", "start", "controlturn:deadline_cancel", "end"}},
		{"cancelled", acp.PromptResult{SessionID: bridgeSessionID, StopReason: "cancelled", CancellationReason: "explicit"}, turnlog.Cancelled, "cancelled", []string{"submit", "start", "end"}},
		{"max_tokens is unmapped", acp.PromptResult{SessionID: bridgeSessionID, StopReason: "max_tokens"}, turnlog.Unmapped, "max_tokens", []string{"submit", "start", "end"}},
		{"refusal is unmapped", acp.PromptResult{SessionID: bridgeSessionID, StopReason: "refusal"}, turnlog.Unmapped, "refusal", []string{"submit", "start", "end"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bridge, recorder := recordedBridge(&fixturePromptController{result: tc.result})
			settle(t, bridge, "inp_00000000000000000000000000", "[Teamup input inp_00000000000000000000000000] wake")
			turn := recorder.Only()
			if turn == nil || turn.Terminal == nil || turn.Terminal.Disposition != tc.want || turn.Terminal.NativeTerminal != tc.raw {
				t.Fatalf("recorded = %+v / %+v calls=%v", turn, turn.Terminal, recorder.Snapshot())
			}
			if got := recorder.Snapshot(); len(got) != len(tc.calls) {
				t.Fatalf("calls = %v, want %v", got, tc.calls)
			} else {
				for i := range got {
					if got[i] != tc.calls[i] {
						t.Fatalf("calls = %v, want %v", got, tc.calls)
					}
				}
			}
			if sub := turn.Submission; sub.BindingID != recordedBinding || sub.NativeSessionID != bridgeSessionID || sub.NativeInputID != "inp_00000000000000000000000000" || sub.Trigger != turnlog.TriggerWake {
				t.Fatalf("submission = %+v", sub)
			}
		})
	}
}

func TestPromptErrorsMapToTheirDispositions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		state    string
		wantEnd  turnlog.Disposition
		wantCall string
	}{
		{"jsonrpc error", &acp.ControllerError{Kind: acp.ErrorRemote, Operation: "session/prompt", Message: "rejected by Copilot", OutcomeUnknown: true}, "ended", turnlog.Failed, "end"},
		{"manager wait expired", &acp.ControllerError{Kind: acp.ErrorTimeout, Operation: "session/prompt", Message: "deadline", OutcomeUnknown: true}, "ended", turnlog.TimedOut, "end"},
		{"transport fault", &acp.ControllerError{Kind: acp.ErrorTransport, Operation: "session/prompt", Message: "exited", OutcomeUnknown: true}, "ended", turnlog.ConnectionLost, "end"},
		{"definite rejection", &acp.ControllerError{Operation: "session/prompt", Message: "rejected", DefiniteNoEffect: true}, "rejected", "", "reject"},
		{"unclassified fault", &acp.ControllerError{Kind: acp.ErrorProtocol, Operation: "session/prompt", Message: "odd", OutcomeUnknown: true}, "submitted", "", "uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bridge, recorder := recordedBridge(&fixturePromptController{err: tc.err})
			settle(t, bridge, "inp_00000000000000000000000000", "wake")
			turn := recorder.Only()
			if turn.State != tc.state || (tc.wantEnd != "" && turn.Terminal.Disposition != tc.wantEnd) || !recorder.WaitFor(tc.wantCall, time.Second) {
				t.Fatalf("recorded = %+v calls=%v", turn, recorder.Snapshot())
			}
		})
	}
}

// A repeat of the same input does not write a second record.
func TestReplayedDeliveryWritesOneRecord(t *testing.T) {
	controller := &blockingPromptController{started: make(chan struct{}), release: make(chan struct{})}
	bridge, recorder := recordedBridge(controller)
	request := streamFrame{ID: 1, InputID: "inp_00000000000000000000000000", Text: "one prompt"}
	bridge.startDelivery(context.Background(), request)
	request.ID = 2
	bridge.startDelivery(context.Background(), request)
	<-controller.started
	close(controller.release)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := bridge.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Only() == nil {
		t.Fatalf("calls = %v", recorder.Snapshot())
	}
}

// A bridge with no recorder, or one with no binding, writes nothing.
func TestBridgeWithoutARecorderDeliversUnchanged(t *testing.T) {
	bridge := &Bridge{sessionID: bridgeSessionID, controller: &fixturePromptController{result: acp.PromptResult{SessionID: bridgeSessionID, StopReason: "end_turn"}}}
	if outcome := bridge.executePrompt(context.Background(), "one prompt"); outcome.Outcome != "succeeded" {
		t.Fatalf("outcome = %#v", outcome)
	}
}

type orderedPromptController struct {
	recorder *turnlogtest.FakeRecorder
	seen     []string
}

func (c *orderedPromptController) Prompt(context.Context, string, string) (acp.PromptResult, error) {
	c.seen = c.recorder.Snapshot()
	return acp.PromptResult{SessionID: bridgeSessionID, StopReason: "end_turn"}, nil
}

func TestTheRecordExistsBeforeTheNativePromptIsSent(t *testing.T) {
	recorder := turnlogtest.NewFakeRecorder()
	controller := &orderedPromptController{recorder: recorder}
	bridge := &Bridge{sessionID: bridgeSessionID, controller: controller, deliveries: make(map[string]*deliveryExecution)}
	bridge.SetRecorder(recorder, recordedBinding)
	settle(t, bridge, "inp_00000000000000000000000000", "wake")
	if len(controller.seen) != 2 || controller.seen[0] != "submit" || controller.seen[1] != "start" {
		t.Fatalf("calls at the native prompt = %v", controller.seen)
	}
}

// With a real store: the prompt in flight is the worker's active turn, so a
// control reaches it, and a record from an earlier, faulted submission does
// not.
func TestRunningCopilotPromptIsTheActiveTurnForControls(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(ctx, filepath.Join(dir, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	profile := json.RawMessage(`{"model":"m","reasoning_effort":"low","sandbox":"danger-full-access"}`)
	binding, _, _, err := state.CreateSpawn(ctx, store.SpawnRequest{CommandID: "cmd_copilot_active", InputDigest: strings.Repeat("a", 64), ProfileID: "default",
		AdapterID: "copilot-acp", AdapterVersion: "fixture", SubjectNamespace: "copilot", ProfileSnapshot: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(ctx, "cmd_copilot_active", "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err = state.SetNativeIdentity(ctx, "cmd_copilot_active", "copilot", bridgeSessionID); err != nil {
		t.Fatal(err)
	}
	// An earlier submission whose delivery was left uncertain.
	digest, size := turnlog.Digest("older")
	stale, err := state.Submit(ctx, turnlog.Submission{BindingID: binding.ID, NativeSessionID: bridgeSessionID, Trigger: turnlog.TriggerWake,
		NativeInputID: "inp_00000000000000000000000004", NativeKey: "inp_00000000000000000000000004", TextSHA256: digest, TextBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Uncertain(ctx, stale, "transport fault"); err != nil {
		t.Fatal(err)
	}
	controller := &blockingPromptController{started: make(chan struct{}), release: make(chan struct{})}
	bridge := &Bridge{sessionID: bridgeSessionID, controller: controller, deliveries: make(map[string]*deliveryExecution)}
	bridge.SetRecorder(state, binding.ID)
	done := make(chan struct{})
	go func() {
		settle(t, bridge, "inp_00000000000000000000000000", "running prompt")
		close(done)
	}()
	<-controller.started
	if err := state.Control(ctx, binding.ID, turnlog.ControlStopTask, "requested"); err != nil {
		t.Fatal(err)
	}
	turns, err := state.ListTurns(ctx, binding.ID, 0, 10)
	if err != nil || len(turns) != 2 {
		t.Fatalf("turns = %+v %v", turns, err)
	}
	running, older := turns[0], turns[1]
	if running.StartedAt == nil || len(running.ControlEvents) != 1 || older.TurnID != stale || len(older.ControlEvents) != 0 {
		t.Fatalf("running=%+v older=%+v", running, older)
	}
	close(controller.release)
	<-done
	if ended, err := state.GetTurn(ctx, running.TurnID); err != nil || ended.State != turnlog.StateEnded {
		t.Fatalf("ended = %+v %v", ended, err)
	}
}

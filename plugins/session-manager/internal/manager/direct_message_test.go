package manager

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudedriver"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexdriver"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

type directory map[string]string

func (d directory) MemberDisplayName(_ context.Context, id string) (string, error) {
	if name, ok := d[id]; ok {
		return name, nil
	}
	return "", errors.New("unknown member")
}

const author = "mem_00000000000000000000000a10"

func alice() Requester { return Requester{Role: "coordinator", MemberID: author} }

// codexPlane stands in for a Codex control plane's in-process delivery.
type codexPlane struct {
	CodexControlPlane
	mu       sync.Mutex
	requests []codexdriver.Request
	answer   func(codexdriver.Request) codexdriver.Response
}

func (p *codexPlane) Deliver(_ context.Context, request codexdriver.Request) codexdriver.Response {
	p.mu.Lock()
	p.requests = append(p.requests, request)
	answer := p.answer
	p.mu.Unlock()
	return answer(request)
}

// sent are the start requests; status reads are counted apart.
func (p *codexPlane) sent() []codexdriver.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	var starts []codexdriver.Request
	for _, request := range p.requests {
		if request.MethodID != codexdriver.StatusMethodID {
			starts = append(starts, request)
		}
	}
	return starts
}

func busy(request codexdriver.Request) codexdriver.Response {
	return codexdriver.Response{Version: codexdriver.ProtocolVersion, InputID: request.InputID, Outcome: "failed", Code: "native_busy"}
}

func started(request codexdriver.Request) codexdriver.Response {
	return codexdriver.Response{Version: codexdriver.ProtocolVersion, InputID: request.InputID, NativeThreadID: request.NativeThreadID,
		ActiveTurnID: nativeTurn, Outcome: "succeeded", ReceiptState: "turn_started"}
}

// testMessageLimit is the project's max_message_bytes in these tests.
const testMessageLimit = 1024

func codexMessaging(t *testing.T) (*NativeManager, string, *codexPlane) {
	t.Helper()
	manager, bindingID := spawnedCodex(t)
	manager.SetMemberDirectory(directory{author: "Alice"})
	manager.SetMessageLimit(testMessageLimit)
	manager.mu.Lock()
	control := manager.controls[bindingID]
	plane := &codexPlane{CodexControlPlane: control.plane, answer: started}
	control.plane = plane
	manager.mu.Unlock()
	return manager, bindingID, plane
}

func send(t *testing.T, manager *NativeManager, bindingID, text, key string) MessageResult {
	t.Helper()
	result, err := manager.SendMessage(authorizedContext(), alice(), operations.MessageInput{BindingID: bindingID, Text: text, IdempotencyKey: key})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func payloadKept(t *testing.T, manager *NativeManager, turnID string) (string, string) {
	t.Helper()
	message, err := manager.store.GetDirect(authorizedContext(), turnID)
	if err != nil {
		t.Fatal(err)
	}
	return message.Text, message.AttemptState
}

func TestDirectHeaderIsExactAndTheNameIsOneSafeLine(t *testing.T) {
	got := directHeader("chat_00000000000000000000000004", "Alice")
	want := "[Teamup direct message chat_00000000000000000000000004 from Alice]\n" +
		"This is a direct message, not a room message. Your reply here is shown to Alice.\n\n"
	if got != want {
		t.Fatalf("header = %q", got)
	}
	for in, out := range map[string]string{"Al\nice": "Al ice", "a]b": "a b", "  ": "the room", "x\x00y": "x y", "Ünï": "Ünï"} {
		if got := headerName(in); got != out {
			t.Errorf("headerName(%q) = %q, want %q", in, got, out)
		}
	}
}

// Codex takes a direct message only on an idle thread, as a new turn: never a
// steer, which would fold it into the running turn. A busy answer keeps the
// message waiting in its place with its text; the next pass submits it.
func TestCodexDirectMessageWaitsForIdleAndNeverSteers(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = busy
	first := send(t, manager, bindingID, "first", "k1")
	second := send(t, manager, bindingID, "second", "k2")
	if first.Turn.State != "pending" || first.Turn.Delivery != "queued" || second.Turn.State != "pending" {
		t.Fatalf("while busy: %+v %+v", first.Turn, second.Turn)
	}
	for _, request := range plane.sent() {
		if request.MethodID != codexdriver.StartTurnMethodID {
			t.Fatalf("a direct message used %s", request.MethodID)
		}
	}
	// The head is retried, not the second: the queue is FIFO.
	if tail := plane.sent(); len(tail) == 0 || tail[len(tail)-1].InputID != first.Turn.NativeInputID {
		t.Fatalf("requests = %+v", tail)
	}
	if text, state := payloadKept(t, manager, first.Turn.TurnID); text != "first" || state != "queued" {
		t.Fatalf("busy lost the payload: %q %q", text, state)
	}
	plane.answer = started
	manager.dispatchDirectNow(authorizedContext(), bindingID)
	sent := plane.sent()
	var order []string
	for _, request := range sent {
		if request.InputID == first.Turn.NativeInputID || request.InputID == second.Turn.NativeInputID {
			order = append(order, request.InputID)
		}
	}
	if len(order) < 2 || order[len(order)-2] != first.Turn.NativeInputID || order[len(order)-1] != second.Turn.NativeInputID {
		t.Fatalf("not FIFO: %v", order)
	}
	for _, id := range []string{first.Turn.TurnID, second.Turn.TurnID} {
		turn, err := manager.store.GetTurn(authorizedContext(), id)
		if err != nil || turn.State != turnlog.StateSubmitted || turn.NativeSessionID != nativeThread || turn.NativeKey == "" {
			t.Fatalf("%+v %v", turn, err)
		}
		if text, state := payloadKept(t, manager, id); text == "" || state != turnlog.AttemptAdmitted {
			t.Fatalf("admission lost custody before correlation: %q %q", text, state)
		}
	}
	// What the worker is sent is the header plus the author's text, with the
	// chat ID in it, under the minted input ID.
	last := sent[len(sent)-1]
	if !strings.HasPrefix(last.Text, "[Teamup direct message "+second.Turn.DirectMessageID+" from Alice]\n") || !strings.HasSuffix(last.Text, "\n\nsecond") ||
		!turnlog.ValidID("inp", last.InputID) || !turnlog.ValidID("chat", second.Turn.DirectMessageID) || strings.Contains(last.InputID, "chat_") {
		t.Fatalf("sent = %+v", last)
	}
	if digest, size := turnlog.Digest(last.Text); mustTurn(t, manager, second.Turn.TurnID).TextSHA256 != digest || mustTurn(t, manager, second.Turn.TurnID).TextBytes != size {
		t.Fatal("the recorded digest is not that of the submitted text")
	}
}

func TestSteerPromotesFIFOHeadIntoRunningCodexTurnAndReplays(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
		}
		return busy(request)
	}
	first := send(t, manager, bindingID, "first", "send-1")
	second := send(t, manager, bindingID, "second", "send-2")
	if first.Turn.State != string(turnlog.StatePending) || second.Turn.State != string(turnlog.StatePending) {
		t.Fatalf("queued = %+v %+v", first.Turn, second.Turn)
	}
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		switch request.MethodID {
		case codexdriver.StatusMethodID:
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
		case codexdriver.SteerMethodID:
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, InputID: request.InputID, NativeThreadID: request.NativeThreadID,
				ActiveTurnID: nativeTurn, Outcome: "succeeded", ReceiptState: "steered"}
		default:
			return busy(request)
		}
	}
	input := operations.MessageSteerInput{TurnID: first.Turn.TurnID, IdempotencyKey: "steer-1"}
	result, err := manager.SteerMessage(authorizedContext(), alice(), input)
	if err != nil || result.Turn.SteeredInto != nativeTurn || result.Turn.State != string(turnlog.StateSubmitted) {
		t.Fatalf("steer = %+v, %v", result, err)
	}
	if got := plane.sent(); got[len(got)-1].MethodID != codexdriver.SteerMethodID || got[len(got)-1].InputID != first.Turn.NativeInputID || got[len(got)-1].ExpectedTurnID != nativeTurn {
		t.Fatalf("requests = %+v", got)
	}
	replayed, err := manager.SteerMessage(authorizedContext(), alice(), input)
	if err != nil || !replayed.Replayed || replayed.Turn.SteeredInto != nativeTurn {
		t.Fatalf("replay = %+v, %v", replayed, err)
	}
	if _, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: second.Turn.TurnID, IdempotencyKey: "steer-1"}); !errors.Is(err, store.ErrCommandConflict) {
		t.Fatalf("conflicting replay = %v", err)
	}
	if _, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: first.Turn.TurnID, IdempotencyKey: "new-key"}); err == nil {
		t.Fatal("a submitted row accepted a new steer key")
	} else {
		var notSteerable NotSteerableError
		if !errors.As(err, &notSteerable) || notSteerable.Reason != "not_pending" {
			t.Fatalf("submitted row = %v", err)
		}
	}
}

func TestSteerStartsHeadIfTurnEndedAndRefusesNonHead(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
		}
		return busy(request)
	}
	first := send(t, manager, bindingID, "first", "send-1")
	second := send(t, manager, bindingID, "second", "send-2")
	_, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: second.Turn.TurnID, IdempotencyKey: "non-head"})
	var target NotSteerableError
	if !errors.As(err, &target) || target.Reason != "not_head" {
		t.Fatalf("non-head = %v", err)
	}
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "idle"}
		}
		return started(request)
	}
	result, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: first.Turn.TurnID, IdempotencyKey: "idle-start"})
	if err != nil || result.Turn.State != string(turnlog.StateSubmitted) || result.Turn.SteeredInto != "" {
		t.Fatalf("idle start = %+v, %v", result, err)
	}
	if got := plane.sent(); got[len(got)-1].MethodID != codexdriver.StartTurnMethodID {
		t.Fatalf("requests = %+v", got)
	}
}

func TestSteerMissRollsBackAndUnknownRemainsUncertain(t *testing.T) {
	for _, test := range []struct{ name, outcome, code string }{{"miss", "failed", "native_not_active"}, {"unknown", "outcome_unknown", "native_outcome_unknown"}} {
		t.Run(test.name, func(t *testing.T) {
			manager, bindingID, plane := codexMessaging(t)
			plane.answer = func(request codexdriver.Request) codexdriver.Response {
				if request.MethodID == codexdriver.StatusMethodID {
					return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
				}
				return busy(request)
			}
			message := send(t, manager, bindingID, "first", "send")
			plane.answer = func(request codexdriver.Request) codexdriver.Response {
				if request.MethodID == codexdriver.StatusMethodID {
					return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
				}
				return codexdriver.Response{Version: codexdriver.ProtocolVersion, Outcome: test.outcome, Code: test.code, Summary: "fixture"}
			}
			result, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: message.Turn.TurnID, IdempotencyKey: "steer"})
			if test.outcome == "failed" {
				var missed SteerMissedError
				if !errors.As(err, &missed) || mustTurn(t, manager, message.Turn.TurnID).State != turnlog.StatePending {
					t.Fatalf("miss = %+v, %v", result, err)
				}
			} else if err != nil || result.Turn.Delivery != turnlog.AttemptUncertain || result.Turn.Error == "" {
				t.Fatalf("unknown = %+v, %v", result, err)
			}
		})
	}
}

func queueDirect(t *testing.T, manager *NativeManager, bindingID, text, key string) store.DirectMessage {
	t.Helper()
	message, replayed, err := manager.store.SendDirect(authorizedContext(), store.DirectRequest{BindingID: bindingID, AuthorMemberID: author, Text: text}, key)
	if err != nil || replayed {
		t.Fatalf("queue direct: replayed=%v err=%v", replayed, err)
	}
	return message
}

type steerCall struct {
	result MessageResult
	err    error
}

// The queue pump and an explicit steer serialize on the binding dispatch lock.
// The barrier holds the pump inside the control plane so the steer is known to
// be contending while the pump owns the lock; exactly one native effect follows.
func TestSteerRacePumpOwnsSharedDispatchLock(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	message := queueDirect(t, manager, bindingID, "one", "send-race-lock")
	statusEntered := make(chan struct{})
	releaseStatus := make(chan struct{})
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			close(statusEntered)
			<-releaseStatus
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "idle"}
		}
		return started(request)
	}
	pumpDone := make(chan struct{})
	go func() { manager.dispatchDirect(authorizedContext(), bindingID); close(pumpDone) }()
	<-statusEntered
	steerStarted := make(chan struct{})
	steerDone := make(chan steerCall, 1)
	go func() {
		close(steerStarted)
		result, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: message.Turn.TurnID, IdempotencyKey: "steer-race-lock"})
		steerDone <- steerCall{result, err}
	}()
	<-steerStarted
	select {
	case got := <-steerDone:
		t.Fatalf("steer passed the pump lock: %+v", got)
	default:
	}
	close(releaseStatus)
	<-pumpDone
	got := <-steerDone
	var notSteerable NotSteerableError
	if !errors.As(got.err, &notSteerable) || notSteerable.Reason != "not_pending" {
		t.Fatalf("losing steer = %+v", got)
	}
	if effects := plane.sent(); len(effects) != 1 || effects[0].MethodID != codexdriver.StartTurnMethodID || effects[0].InputID != message.Turn.NativeInputID {
		t.Fatalf("native effects = %+v", effects)
	}
}

// A turn may end after the steer operation begins but before it claims the
// queued row for native submission. The status barrier makes that ordering
// explicit and the operation must choose start, not steer.
func TestSteerRaceTurnEndsBeforeSubmissionClaimStartsHead(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	message := queueDirect(t, manager, bindingID, "one", "send-race-idle")
	statusEntered := make(chan struct{})
	turnEnded := make(chan struct{})
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			close(statusEntered)
			<-turnEnded
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "idle"}
		}
		return started(request)
	}
	done := make(chan steerCall, 1)
	go func() {
		result, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: message.Turn.TurnID, IdempotencyKey: "steer-race-idle"})
		done <- steerCall{result, err}
	}()
	<-statusEntered
	close(turnEnded)
	got := <-done
	if got.err != nil || got.result.Turn.SteeredInto != "" || got.result.Turn.State != string(turnlog.StateSubmitted) {
		t.Fatalf("start result = %+v", got)
	}
	if effects := plane.sent(); len(effects) != 1 || effects[0].MethodID != codexdriver.StartTurnMethodID {
		t.Fatalf("native effects = %+v", effects)
	}
}

func TestSteerRaceReplacementTurnFenceRollsBackThenPumpStartsSameHead(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	message := queueDirect(t, manager, bindingID, "one", "send-race-replace")
	effectEntered := make(chan codexdriver.Request, 1)
	releaseEffect := make(chan struct{})
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		switch request.MethodID {
		case codexdriver.StatusMethodID:
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
		case codexdriver.SteerMethodID:
			effectEntered <- request
			<-releaseEffect
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Outcome: "failed", Code: "native_not_active"}
		default:
			return started(request)
		}
	}
	done := make(chan steerCall, 1)
	go func() {
		result, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: message.Turn.TurnID, IdempotencyKey: "steer-race-replace"})
		done <- steerCall{result, err}
	}()
	request := <-effectEntered
	if request.ExpectedTurnID != nativeTurn {
		t.Fatalf("expected-turn fence = %q", request.ExpectedTurnID)
	}
	close(releaseEffect) // the native side now observes a replacement turn
	got := <-done
	var missed SteerMissedError
	if !errors.As(got.err, &missed) {
		t.Fatalf("fenced steer = %+v", got)
	}
	head, found, err := manager.store.NextDirect(authorizedContext(), bindingID)
	if err != nil || !found || head.Turn.TurnID != message.Turn.TurnID || head.AttemptState != turnlog.AttemptQueued {
		t.Fatalf("rolled-back head = %+v found=%v err=%v", head, found, err)
	}
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "idle"}
		}
		return started(request)
	}
	manager.dispatchDirect(authorizedContext(), bindingID)
	turn := mustTurn(t, manager, message.Turn.TurnID)
	if turn.State != turnlog.StateSubmitted || turn.NativeInputID != message.Turn.NativeInputID {
		t.Fatalf("pumped head = %+v", turn)
	}
}

func TestSteerRaceTurnEndsAfterAcceptanceKeepsCorrelation(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	message := queueDirect(t, manager, bindingID, "one", "send-race-ended")
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
		}
		return codexdriver.Response{Version: codexdriver.ProtocolVersion, Outcome: "succeeded", ActiveTurnID: nativeTurn, ReceiptState: "steered"}
	}
	result, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: message.Turn.TurnID, IdempotencyKey: "steer-race-ended"})
	if err != nil || result.Turn.SteeredInto != nativeTurn {
		t.Fatalf("accepted steer = %+v err=%v", result, err)
	}
	if err := manager.store.End(authorizedContext(), message.Turn.TurnID, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "completed"}); err != nil {
		t.Fatal(err)
	}
	ended := mustTurn(t, manager, message.Turn.TurnID)
	if ended.State != turnlog.StateEnded || ended.NativeTurnID != nativeTurn || ended.SteeredInto != nativeTurn {
		t.Fatalf("ended correlation = %+v", ended)
	}
}

func TestSteerRaceRestartReconcilesAcceptedWithoutSecondNativeSend(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	message := queueDirect(t, manager, bindingID, "one", "send-race-restart")
	ctx := authorizedContext()
	if _, _, err := manager.store.ClaimDirectSteer(ctx, author, "steer-race-restart", message.Turn.TurnID); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.SetDirectSteerMode(ctx, author, "steer-race-restart", "steer"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.store.BeginDirectSubmission(ctx, message.Turn.TurnID, nativeThread, message.Turn.NativeInputID, directHeader(message.Turn.DirectMessageID, "Alice")+message.Text); err != nil {
		t.Fatal(err)
	}
	manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": foundFinder{}}})
	if err := manager.reconcileTurnLog(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := manager.SteerMessage(ctx, alice(), operations.MessageSteerInput{TurnID: message.Turn.TurnID, IdempotencyKey: "steer-race-restart"})
	if err != nil || !result.Replayed || result.Turn.SteeredInto != "native-late" {
		t.Fatalf("restart replay = %+v err=%v", result, err)
	}
	if effects := plane.sent(); len(effects) != 0 {
		t.Fatalf("restart duplicated native send: %+v", effects)
	}
}

func TestSteerServerRefusesNonCodexBinding(t *testing.T) {
	manager, bindingID, _, _ := copilotWorker(t, "copilot-no-steer")
	message := send(t, manager, bindingID, "not steerable", "send")
	if _, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: message.Turn.TurnID, IdempotencyKey: "steer"}); !errors.Is(err, ErrSteerNotOffered) {
		t.Fatalf("steer = %v", err)
	}
}

func mustTurn(t *testing.T, manager *NativeManager, id string) turnlog.Turn {
	t.Helper()
	turn, err := manager.store.GetTurn(authorizedContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

// The Codex driver's definite refusals end the message (and delete its text);
// an unknown answer keeps the text and the attempt for reconciliation.
func TestCodexRefusalEndsTheMessageAndAnUnknownAnswerKeepsIt(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = func(r codexdriver.Request) codexdriver.Response {
		return codexdriver.Response{Version: codexdriver.ProtocolVersion, InputID: r.InputID, Outcome: "failed", Code: "native_not_executed"}
	}
	refused := send(t, manager, bindingID, "refused", "k1")
	turn := mustTurn(t, manager, refused.Turn.TurnID)
	if turn.State != turnlog.StateRejected || turn.RejectReason != "native_not_executed" {
		t.Fatalf("%+v", turn)
	}
	if text, state := payloadKept(t, manager, refused.Turn.TurnID); text != "" || state != "" {
		t.Fatal("a refused message kept its payload")
	}
	plane.answer = func(r codexdriver.Request) codexdriver.Response {
		return codexdriver.Response{Version: codexdriver.ProtocolVersion, InputID: r.InputID, Outcome: "outcome_unknown", Code: "native_outcome_unknown", Summary: "receipt lost"}
	}
	unsure := send(t, manager, bindingID, "unsure", "k2")
	turn = mustTurn(t, manager, unsure.Turn.TurnID)
	if turn.State != turnlog.StateSubmitted || !strings.Contains(turn.Error, "receipt lost") {
		t.Fatalf("%+v", turn)
	}
	if text, state := payloadKept(t, manager, unsure.Turn.TurnID); text != "unsure" || state != turnlog.AttemptUncertain {
		t.Fatalf("an uncertain submit lost its payload: %q %q", text, state)
	}
	if unsure.Turn.NativeInputID == "" || mustTurn(t, manager, unsure.Turn.TurnID).NativeKey != unsure.Turn.NativeInputID {
		t.Fatal("the native key is the Codex input ID")
	}
}

func TestSendIsIdempotentAndCancelResendAndDiscardFollowTheirRules(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = busy
	first := send(t, manager, bindingID, "wait for me", "key-1")
	again := send(t, manager, bindingID, "wait for me", "key-1")
	if !again.Replayed || again.Turn.TurnID != first.Turn.TurnID || again.Turn.DirectMessageID != first.Turn.DirectMessageID {
		t.Fatalf("replay = %+v", again)
	}
	if _, err := manager.SendMessage(authorizedContext(), alice(), operations.MessageInput{BindingID: bindingID, Text: "different", IdempotencyKey: "key-1"}); !errors.Is(err, store.ErrCommandConflict) {
		t.Fatalf("a different request under one key = %v", err)
	}
	// Only a waiting message cancels; only its author or an operator may.
	stranger := Requester{Role: "coordinator", MemberID: "mem_00000000000000000000000b20"}
	if _, err := manager.CancelMessage(authorizedContext(), stranger, operations.MessageTurnInput{TurnID: first.Turn.TurnID}); !errors.Is(err, store.ErrNotAuthorized) {
		t.Fatalf("stranger cancel = %v", err)
	}
	cancelled, err := manager.CancelMessage(authorizedContext(), alice(), operations.MessageTurnInput{TurnID: first.Turn.TurnID})
	if err != nil || cancelled.Turn.State != "cancelled_before_submit" {
		t.Fatalf("%+v %v", cancelled, err)
	}
	if text, state := payloadKept(t, manager, first.Turn.TurnID); text != "" || state != "" {
		t.Fatal("a cancelled message kept its payload")
	}
	// An uncertain message: Send again makes a new message with new IDs from the
	// kept text and deletes the old payload; Discard deletes it without sending.
	plane.answer = func(r codexdriver.Request) codexdriver.Response {
		return codexdriver.Response{Version: codexdriver.ProtocolVersion, InputID: r.InputID, Outcome: "outcome_unknown", Code: "native_outcome_unknown", Summary: "lost"}
	}
	unsure := send(t, manager, bindingID, "maybe sent", "key-2")
	if _, err := manager.store.GetDirect(authorizedContext(), unsure.Turn.TurnID); err != nil {
		t.Fatal(err)
	}
	// The answer that could not be told made it uncertain at once; a restart's
	// reconciliation with a reader that does not find the key leaves it so.
	if _, state := payloadKept(t, manager, unsure.Turn.TurnID); state != turnlog.AttemptUncertain {
		t.Fatalf("not uncertain: %q", state)
	}
	if _, err := manager.ResendMessage(authorizedContext(), Requester{Role: "coordinator", MemberID: "mem_stranger"}, operations.MessageResendInput{TurnID: unsure.Turn.TurnID, IdempotencyKey: "stranger"}); !errors.Is(err, store.ErrNotAuthorized) {
		t.Fatalf("a stranger's send again = %v", err)
	}
	manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": absentFinder{}}})
	if err := manager.reconcileTurnLog(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	if _, state := payloadKept(t, manager, unsure.Turn.TurnID); state != turnlog.AttemptUncertain {
		t.Fatalf("not uncertain: %q", state)
	}
	plane.answer = started
	resent, err := manager.ResendMessage(authorizedContext(), alice(), operations.MessageResendInput{TurnID: unsure.Turn.TurnID, IdempotencyKey: "again-1"})
	if err != nil || resent.Replayed || resent.Turn.TurnID == unsure.Turn.TurnID || resent.Turn.DirectMessageID == unsure.Turn.DirectMessageID || resent.Turn.NativeInputID == unsure.Turn.NativeInputID {
		t.Fatalf("send again = %+v %v", resent, err)
	}
	if resent.Turn.State != "submitted" {
		t.Fatalf("the new message was not submitted: %+v", resent.Turn)
	}
	if text, state := payloadKept(t, manager, unsure.Turn.TurnID); text != "" || state != "" {
		t.Fatal("send again kept the old payload")
	}
	if old := mustTurn(t, manager, unsure.Turn.TurnID); old.State != turnlog.StateSubmitted {
		t.Fatalf("the old turn stopped being watched: %+v", old)
	}
	if replay, err := manager.ResendMessage(authorizedContext(), alice(), operations.MessageResendInput{TurnID: unsure.Turn.TurnID, IdempotencyKey: "again-1"}); err != nil || !replay.Replayed || replay.Turn.TurnID != resent.Turn.TurnID {
		t.Fatalf("resend replay = %+v %v", replay, err)
	}
}

type absentFinder struct{}

func (absentFinder) Find(context.Context, turnlog.Turn) (turnlog.Finding, error) {
	return turnlog.Finding{Session: turnlog.SessionPresent}, nil
}

type foundFinder struct{ terminal *turnlog.Terminal }

func (f foundFinder) Find(context.Context, turnlog.Turn) (turnlog.Finding, error) {
	return turnlog.Finding{Found: true, NativeTurnID: "native-late", Terminal: f.terminal, Session: turnlog.SessionPresent}, nil
}

// Both crash cuts, at the manager: a restart reconciles an attempting message
// before anything is sent again. Cut 1 (the call may not have gone out): Codex
// keeps the payload as delivery_uncertain and sends nothing. Cut 2 (the call
// was taken): the key is found, the payload is deleted, nothing is sent twice.
// A late arrival of the old key settles the uncertain turn.
func TestCrashCutsAndALateOldKeySettle(t *testing.T) {
	t.Run("cut before the call", func(t *testing.T) {
		manager, bindingID, plane := codexMessaging(t)
		plane.answer = busy
		message := send(t, manager, bindingID, "do it", "k1")
		// The attempt is committed, then the manager dies before the call.
		attempt, err := manager.store.BeginDirectSubmission(authorizedContext(), message.Turn.TurnID, nativeThread, message.Turn.NativeInputID, directHeader(message.Turn.DirectMessageID, "Alice")+"do it")
		if err != nil || attempt.AttemptState != turnlog.AttemptAttempting {
			t.Fatalf("%+v %v", attempt, err)
		}
		before := len(plane.sent())
		manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": absentFinder{}}})
		if err := manager.reconcileTurnLog(authorizedContext()); err != nil {
			t.Fatal(err)
		}
		turn := mustTurn(t, manager, message.Turn.TurnID)
		text, state := payloadKept(t, manager, message.Turn.TurnID)
		if turn.State != turnlog.StateSubmitted || turn.Error != turnlog.DeliveryUncertain || text != "do it" || state != turnlog.AttemptUncertain || len(plane.sent()) != before {
			t.Fatalf("%+v text=%q state=%q sent=%d->%d", turn, text, state, before, len(plane.sent()))
		}
		// The old key arrives late: the uncertain turn settles by it.
		manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": foundFinder{terminal: &turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "completed"}}}})
		if err := manager.reconcileTurnLog(authorizedContext()); err != nil {
			t.Fatal(err)
		}
		late := mustTurn(t, manager, message.Turn.TurnID)
		if late.State != turnlog.StateEnded || late.Disposition != turnlog.Completed || late.NativeTurnID != "native-late" {
			t.Fatalf("%+v", late)
		}
		if text, state := payloadKept(t, manager, message.Turn.TurnID); text != "" || state != "" {
			t.Fatal("a settled message kept its payload")
		}
	})
	t.Run("cut after an accepted call", func(t *testing.T) {
		manager, bindingID, plane := codexMessaging(t)
		plane.answer = busy
		message := send(t, manager, bindingID, "taken", "k1")
		if _, err := manager.store.BeginDirectSubmission(authorizedContext(), message.Turn.TurnID, nativeThread, message.Turn.NativeInputID, directHeader(message.Turn.DirectMessageID, "Alice")+"taken"); err != nil {
			t.Fatal(err)
		}
		before := len(plane.sent())
		manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": foundFinder{}}})
		if err := manager.reconcileTurnLog(authorizedContext()); err != nil {
			t.Fatal(err)
		}
		turn := mustTurn(t, manager, message.Turn.TurnID)
		if turn.State != turnlog.StateSubmitted || turn.NativeTurnID != "native-late" || len(plane.sent()) != before {
			t.Fatalf("%+v sent=%d->%d", turn, before, len(plane.sent()))
		}
		if text, state := payloadKept(t, manager, message.Turn.TurnID); text != "" || state != "" {
			t.Fatal("a found message kept its payload")
		}
	})
}

// A pause keeps messages waiting; so does a worker with no running controller
// or an author whose name cannot be read. Nothing is lost.
func TestMessagesStayWaitingWhileTheWorkerCannotTakeThem(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	manager.SetMemberDirectory(directory{})
	waiting := send(t, manager, bindingID, "no name", "k1")
	if waiting.Turn.State != "pending" || len(plane.sent()) != 0 {
		t.Fatalf("a message went out with no author name: %+v sent=%d", waiting.Turn, len(plane.sent()))
	}
	manager.SetMemberDirectory(directory{author: "Alice"})
	manager.mu.Lock()
	control := manager.controls[bindingID]
	delete(manager.controls, bindingID)
	manager.mu.Unlock()
	manager.dispatchDirectNow(authorizedContext(), bindingID)
	if len(plane.sent()) != 0 {
		t.Fatal("a message went out with no controller")
	}
	manager.mu.Lock()
	manager.controls[bindingID] = control
	manager.mu.Unlock()
	manager.dispatchDirectNow(authorizedContext(), bindingID)
	if mustTurn(t, manager, waiting.Turn.TurnID).State != turnlog.StateSubmitted || len(plane.sent()) != 1 {
		t.Fatalf("not submitted once it could be: sent=%d", len(plane.sent()))
	}
}

func TestMessagingNeedsAManagedSupportedWorker(t *testing.T) {
	manager, _, _ := codexMessaging(t)
	if _, err := manager.SendMessage(authorizedContext(), alice(), operations.MessageInput{BindingID: "bnd_00000000000000000000000000000000", Text: "x", IdempotencyKey: "k"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown worker = %v", err)
	}
	if _, err := manager.CancelMessage(authorizedContext(), alice(), operations.MessageTurnInput{TurnID: "trn_00000000000000000000000004"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown message = %v", err)
	}
}

// Claude queues natively behind a running turn and gives the message its own
// result, so it is submitted at once, under the command UUID derived from the
// session and the minted input ID.
func TestClaudeDirectMessageIsSubmittedAtOnce(t *testing.T) {
	manager, _, runtime := claudeManagerFixture(t)
	manager.config.Workspace = manager.config.Profiles["claude"].Workspace
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-direct"), Input: operations.SpawnInput{HarnessID: "claude"},
	}))
	_ = runtime
	manager.SetMemberDirectory(directory{author: "Alice"})
	type delivered struct{ request claudedriver.Request }
	var got []delivered
	manager.mu.Lock()
	control := manager.claudeControls[spawned.BindingID]
	control.plane = &claudeDeliverPlane{ClaudeControlPlane: control.plane, onDeliver: func(r claudedriver.Request) claudedriver.Response {
		got = append(got, delivered{r})
		return claudedriver.Response{Version: claudedriver.ProtocolVersion, InputID: r.InputID, CommandUUID: r.CommandUUID, NativeSessionID: r.NativeSessionID, Outcome: "succeeded", ReceiptState: "queued"}
	}}
	manager.mu.Unlock()
	result := send(t, manager, spawned.BindingID, "hello claude", "k1")
	if len(got) != 1 || result.Turn.State != "submitted" {
		t.Fatalf("delivered=%d turn=%+v", len(got), result.Turn)
	}
	request := got[0].request
	command, _ := claudedriver.CommandUUID(request.NativeSessionID, request.InputID)
	if request.CommandUUID != command || request.InputID != result.Turn.NativeInputID || !strings.HasPrefix(request.Text, "[Teamup direct message "+result.Turn.DirectMessageID+" from Alice]") {
		t.Fatalf("request = %+v", request)
	}
	if turn := mustTurn(t, manager, result.Turn.TurnID); turn.NativeKey != command {
		t.Fatalf("native key = %q, want the command UUID %q", turn.NativeKey, command)
	}
	if text, state := payloadKept(t, manager, result.Turn.TurnID); text != "hello claude" || state != turnlog.AttemptAdmitted {
		t.Fatal("the queued acknowledgement lost payload custody before correlation")
	}
}

type claudeDeliverPlane struct {
	ClaudeControlPlane
	onDeliver func(claudedriver.Request) claudedriver.Response
}

func (p *claudeDeliverPlane) Deliver(_ context.Context, r claudedriver.Request) claudedriver.Response {
	return p.onDeliver(r)
}

// OpenCode queues the message on the manager's own server under a message ID the
// manager chose (msg_ and the input ID's suffix); an uncertain answer keeps the
// text and the same ID is sent again by the reconciler, which asks the server
// for nothing new.
func TestOpenCodeDirectMessageUsesTheManagersMessageID(t *testing.T) {
	previous := openCodeRetryDelay
	openCodeRetryDelay = time.Millisecond
	defer func() { openCodeRetryDelay = previous }()
	manager, _, runtime := openCodeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-direct"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	manager.SetMemberDirectory(directory{author: "Alice"})
	controller := runtime.controllers[0]
	controller.promptErr = nil
	result := send(t, manager, spawned.BindingID, "hello opencode", "k1")
	if len(controller.prompts) != 1 || result.Turn.State != "submitted" {
		t.Fatalf("prompts=%d turn=%+v", len(controller.prompts), result.Turn)
	}
	prompt := controller.prompts[0]
	wantID := "msg_" + strings.TrimPrefix(result.Turn.NativeInputID, "inp_")
	if prompt.id != wantID || prompt.session != openCodeFixtureSession || !strings.Contains(prompt.text, result.Turn.DirectMessageID) || !strings.HasSuffix(prompt.text, "\n\nhello opencode") {
		t.Fatalf("prompt = %+v want id %s", prompt, wantID)
	}
	if turn := mustTurn(t, manager, result.Turn.TurnID); turn.NativeKey != wantID {
		t.Fatalf("native key = %q", turn.NativeKey)
	}
	if text, state := payloadKept(t, manager, result.Turn.TurnID); text != "hello opencode" || state != turnlog.AttemptAdmitted {
		t.Fatal("an accepted message lost its payload before correlation")
	}
	// A definite refusal ends it; an unknown failure keeps the text.
	controller.promptErr = &managedopencode.PromptError{DefiniteNoEffect: true, Message: "refused"}
	refused := send(t, manager, spawned.BindingID, "refused", "k2")
	if turn := mustTurn(t, manager, refused.Turn.TurnID); turn.State != turnlog.StateRejected {
		t.Fatalf("%+v", turn)
	}
	controller.promptErr = &managedopencode.PromptError{Message: "unknown"}
	sentBefore := len(controller.prompts)
	unsure := send(t, manager, spawned.BindingID, "unsure", "k3")
	// The same ID is tried again, a bounded number of times, before it is left
	// uncertain with its text kept.
	if tries := controller.prompts[sentBefore:]; len(tries) != 1+openCodePromptRetries || tries[0].id != tries[len(tries)-1].id {
		t.Fatalf("tries = %+v", tries)
	}
	if text, state := payloadKept(t, manager, unsure.Turn.TurnID); text != "unsure" || state != turnlog.AttemptUncertain {
		t.Fatalf("%q %q", text, state)
	}
	// An answer that cannot be told once is sent again under the same ID and taken.
	controller.promptErr = nil
	controller.promptErrs = []error{&managedopencode.PromptError{Message: "reset"}}
	sentBefore = len(controller.prompts)
	retried := send(t, manager, spawned.BindingID, "retried", "k5")
	if tries := controller.prompts[sentBefore:]; len(tries) != 2 || tries[0].id != tries[1].id || tries[0].text != tries[1].text {
		t.Fatalf("tries = %+v", tries)
	}
	if turn := mustTurn(t, manager, retried.Turn.TurnID); turn.State != turnlog.StateSubmitted || turn.Error != "" {
		t.Fatalf("%+v", turn)
	}
	if text, state := payloadKept(t, manager, retried.Turn.TurnID); text != "retried" || state != turnlog.AttemptAdmitted {
		t.Fatal("a retried message lost its payload before correlation")
	}
	// A restart in the middle of an attempt leaves it attempting. Reconciliation:
	// absent from the history, OpenCode sends the SAME text under the SAME ID;
	// the text is not rebuilt.
	queued, _, err := manager.store.SendDirect(authorizedContext(), store.DirectRequest{BindingID: spawned.BindingID, AuthorMemberID: author, Text: "crashed"}, "k4")
	if err != nil {
		t.Fatal(err)
	}
	crashed := queued.Turn
	crashedID := "msg_" + strings.TrimPrefix(crashed.NativeInputID, "inp_")
	if _, err := manager.store.BeginDirectSubmission(authorizedContext(), crashed.TurnID, openCodeFixtureSession, crashedID, directHeader(crashed.DirectMessageID, "Alice")+"crashed"); err != nil {
		t.Fatal(err)
	}
	before := len(controller.prompts)
	manager.SetTurnReaders(turnlog.Reconciliation{
		Finders:   map[string]turnlog.Finder{"opencode-service": absentFinder{}},
		Resenders: map[string]turnlog.Resender{"opencode-service": openCodeResender{manager: manager}},
	})
	if err := manager.reconcileTurnLog(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	if len(controller.prompts) != before+1 {
		t.Fatalf("prompts %d -> %d", before, len(controller.prompts))
	}
	again := controller.prompts[len(controller.prompts)-1]
	if again.id != crashedID || !strings.HasSuffix(again.text, "\n\ncrashed") || !strings.Contains(again.text, crashed.DirectMessageID) {
		t.Fatalf("resent = %+v", again)
	}
	if text, state := payloadKept(t, manager, crashed.TurnID); text != "crashed" || state != turnlog.AttemptAdmitted {
		t.Fatal("a resent message lost payload custody before correlation")
	}
}

// Copilot goes one prompt at a time: nothing goes out while one is open, and the
// header's chat ID is the marker the history is matched by.
func TestCopilotDirectMessageWaitsForNoOpenPromptAndGoesOneAtATime(t *testing.T) {
	manager, _, runtime := copilotManagerFixture(t)
	reference := copilotFixtureSession
	managed := successfulProjection(t, manager.Enroll(authorizedContext(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-direct"),
		Input: operations.EnrollInput{HarnessID: "copilot", ProfileID: "copilot", NativeConversationID: reference},
	}))
	manager.SetMemberDirectory(directory{author: "Alice"})
	controller, bridge := runtime.controllers[0], runtime.bridges[0]
	controller.active = true
	waiting := send(t, manager, managed.BindingID, "first", "k1")
	if waiting.Turn.State != "pending" || len(bridge.direct) != 0 {
		t.Fatalf("a message went out while a prompt was open: %+v", waiting.Turn)
	}
	controller.active = false
	manager.dispatchDirectNow(authorizedContext(), managed.BindingID)
	if len(bridge.direct) != 1 {
		t.Fatalf("direct = %d", len(bridge.direct))
	}
	sent := bridge.direct[0]
	if sent.input != waiting.Turn.NativeInputID || !strings.HasPrefix(sent.text, "[Teamup direct message "+waiting.Turn.DirectMessageID+" from Alice]") {
		t.Fatalf("sent = %+v", sent)
	}
	if turn := mustTurn(t, manager, waiting.Turn.TurnID); turn.NativeKey != waiting.Turn.DirectMessageID || turn.State != turnlog.StateSubmitted {
		t.Fatalf("%+v", turn)
	}
	// While that prompt is unresolved a second message waits its turn.
	second := send(t, manager, managed.BindingID, "second", "k2")
	if second.Turn.State != "pending" || len(bridge.direct) != 1 {
		t.Fatalf("a second prompt went out: %+v direct=%d", second.Turn, len(bridge.direct))
	}
	// A refusal before anything was sent ends the message.
	manager.mu.Lock()
	manager.copilotControls[managed.BindingID].controller.(*fakeCopilotController).active = false
	manager.mu.Unlock()
	bridge.open = false
	if err := manager.store.Admit(authorizedContext(), waiting.Turn.TurnID, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	bridge.refuse = &copilotbridge.DirectRefusal{Code: "delivery_conflict", Summary: "x"}
	manager.dispatchDirectNow(authorizedContext(), managed.BindingID)
	if turn := mustTurn(t, manager, second.Turn.TurnID); turn.State != turnlog.StateRejected || turn.RejectReason != "delivery_conflict" {
		t.Fatalf("%+v", turn)
	}
}

func copilotWorker(t *testing.T, name string) (*NativeManager, string, *fakeCopilotBridge, *fakeCopilotController) {
	t.Helper()
	manager, _, runtime := copilotManagerFixture(t)
	managed := successfulProjection(t, manager.Enroll(authorizedContext(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest(name),
		Input: operations.EnrollInput{HarnessID: "copilot", ProfileID: "copilot", NativeConversationID: copilotFixtureSession},
	}))
	manager.SetMemberDirectory(directory{author: "Alice"})
	return manager, managed.BindingID, runtime.bridges[0], runtime.controllers[0]
}

// A Copilot message whose delivery turns out uncertain does not hold the ones
// behind it: only an open prompt does. The uncertain one can still be sent
// again or discarded.
func TestCopilotUncertainMessageDoesNotBlockTheNextOne(t *testing.T) {
	manager, bindingID, bridge, _ := copilotWorker(t, "copilot-uncertain")
	first := send(t, manager, bindingID, "first", "k1")
	if len(bridge.direct) != 1 {
		t.Fatalf("direct = %d", len(bridge.direct))
	}
	// The prompt ends in a fault that cannot be told: the bridge records it.
	if err := manager.store.Uncertain(authorizedContext(), first.Turn.TurnID, "connection reset"); err != nil {
		t.Fatal(err)
	}
	bridge.open = false
	if text, state := payloadKept(t, manager, first.Turn.TurnID); text != "first" || state != turnlog.AttemptUncertain {
		t.Fatalf("%q %q", text, state)
	}
	second := send(t, manager, bindingID, "second", "k2")
	if len(bridge.direct) != 2 || second.Turn.State != "submitted" {
		t.Fatalf("the next message did not go out: direct=%d %+v", len(bridge.direct), second.Turn)
	}
	// While that prompt is open a third waits.
	third := send(t, manager, bindingID, "third", "k3")
	if len(bridge.direct) != 2 || third.Turn.State != "pending" {
		t.Fatalf("a third went out over an open prompt: direct=%d %+v", len(bridge.direct), third.Turn)
	}
	// The uncertain one is offered to its author again.
	resent, err := manager.ResendMessage(authorizedContext(), alice(), operations.MessageResendInput{TurnID: first.Turn.TurnID, IdempotencyKey: "again"})
	if err != nil || resent.Turn.TurnID == first.Turn.TurnID {
		t.Fatalf("%+v %v", resent, err)
	}
}

// A prompt that ends with no admission leaves its message uncertain, not
// attempting.
func TestCopilotPromptEndedWithoutAdmissionLeavesTheMessageUncertain(t *testing.T) {
	manager, bindingID, bridge, _ := copilotWorker(t, "copilot-ended")
	first := send(t, manager, bindingID, "first", "k1")
	if err := manager.store.End(authorizedContext(), first.Turn.TurnID, turnlog.Terminal{Disposition: turnlog.ConnectionLost, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	bridge.open = false
	if text, state := payloadKept(t, manager, first.Turn.TurnID); text != "first" || state != turnlog.AttemptUncertain {
		t.Fatalf("%q %q", text, state)
	}
	if _, err := manager.DiscardMessage(authorizedContext(), alice(), operations.MessageTurnInput{TurnID: first.Turn.TurnID}); err != nil {
		t.Fatal(err)
	}
}

// An uncertain message is still settled in the same session when its old key
// turns up in the native history: the periodic pass looks for it.
func TestUncertainCopilotMessageSettlesInSessionOnTheLateKey(t *testing.T) {
	previous := directPassInterval
	directPassInterval = 5 * time.Millisecond
	defer func() { directPassInterval = previous }()
	manager, bindingID, bridge, _ := copilotWorker(t, "copilot-late")
	first := send(t, manager, bindingID, "first", "k1")
	if err := manager.store.Uncertain(authorizedContext(), first.Turn.TurnID, "connection reset"); err != nil {
		t.Fatal(err)
	}
	bridge.open = false
	manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"copilot-acp": foundFinder{}}})
	ctx, cancel := context.WithCancel(authorizedContext())
	done := make(chan struct{})
	go func() { manager.RunDirectDispatcher(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, state := payloadKept(t, manager, first.Turn.TurnID)
		if state == "" {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("the late key never settled the message")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if turn := mustTurn(t, manager, first.Turn.TurnID); turn.NativeTurnID != "native-late" || turn.Error != "" {
		t.Fatalf("%+v", turn)
	}
}

// A prompt that ended unadmitted still has its key looked for: found in
// session, the message is admitted, its text goes, and the turn keeps the end
// it already has.
func TestEndedUncertainCopilotMessageSettlesOnTheLateKey(t *testing.T) {
	manager, bindingID, bridge, _ := copilotWorker(t, "copilot-ended-late")
	first := send(t, manager, bindingID, "first", "k1")
	ended := time.Now().Add(-time.Minute).UTC()
	if err := manager.store.End(authorizedContext(), first.Turn.TurnID, turnlog.Terminal{Disposition: turnlog.TimedOut, At: ended}); err != nil {
		t.Fatal(err)
	}
	bridge.open = false
	if _, state := payloadKept(t, manager, first.Turn.TurnID); state != turnlog.AttemptUncertain {
		t.Fatalf("not uncertain: %q", state)
	}
	manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"copilot-acp": foundFinder{}}})
	if err := manager.reconcileTurnLog(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	if text, state := payloadKept(t, manager, first.Turn.TurnID); text != "" || state != "" {
		t.Fatalf("the payload stayed: %q %q", text, state)
	}
	turn := mustTurn(t, manager, first.Turn.TurnID)
	if turn.State != turnlog.StateEnded || turn.Disposition != turnlog.TimedOut || turn.NativeTurnID != "native-late" || turn.Error != "" {
		t.Fatalf("%+v", turn)
	}
	// Send again no longer offers the text.
	if _, err := manager.ResendMessage(authorizedContext(), alice(), operations.MessageResendInput{TurnID: first.Turn.TurnID, IdempotencyKey: "again"}); !errors.Is(err, store.ErrPhase) {
		t.Fatalf("send again after settlement = %v", err)
	}
}

// The direct-message operations through the handler: the operator and a
// resolved coordinator, strict arguments, and the failure codes.
func TestDirectMessageOperationsThroughTheHandler(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = busy
	handler := Handler{Queries: manager.store, Mutator: &mutationRecorder{}, Messages: manager}
	call := func(role, operation, args string) service.Outcome {
		value := command(operation, true, args)
		value.RequesterRole, value.RequesterMember = role, author
		return handler.Handle(authorizedContext(), value)
	}
	body := `{"binding_id":"` + bindingID + `","text":"hi there","idempotency_key":"k1"}`
	for _, role := range []string{"operator", "coordinator"} {
		if out := call(role, "worker.message", strings.Replace(body, "k1", "k-"+role, 1)); out.Terminal != "succeeded" {
			t.Fatalf("%s: %+v", role, out)
		}
	}
	if out := call("agent", "worker.message", body); out.Code != "forbidden" {
		t.Fatalf("a plain agent = %+v", out)
	}
	for name, args := range map[string]string{
		"extra field": `{"binding_id":"` + bindingID + `","text":"x","idempotency_key":"k","extra":1}`,
		"empty text":  `{"binding_id":"` + bindingID + `","text":"","idempotency_key":"k"}`,
		"nul":         `{"binding_id":"` + bindingID + `","text":"a\u0000b","idempotency_key":"k"}`,
		"too long":    `{"binding_id":"` + bindingID + `","text":"` + strings.Repeat("x", testMessageLimit+1) + `","idempotency_key":"k"}`,
		"bad key":     `{"binding_id":"` + bindingID + `","text":"x","idempotency_key":"a b"}`,
		"no key":      `{"binding_id":"` + bindingID + `","text":"x"}`,
		"bad binding": `{"binding_id":"nope","text":"x","idempotency_key":"k"}`,
	} {
		if out := call("operator", "worker.message", args); out.Code != "invalid_arguments" {
			t.Errorf("%s = %+v", name, out)
		}
	}
	// The configured limit is the only text limit: a text of exactly that many
	// bytes is taken, even when JSON writes every byte as six, and one more is not.
	atLimit := strings.Repeat(`\u0001`, testMessageLimit)
	if out := call("operator", "worker.message", `{"binding_id":"`+bindingID+`","text":"`+atLimit+`","idempotency_key":"k-limit"}`); out.Terminal != "succeeded" {
		t.Fatalf("a text at the limit = %+v", out)
	}
	if out := call("operator", "worker.message", `{"binding_id":"`+bindingID+`","text":"`+atLimit+`\u0001","idempotency_key":"k-over"}`); out.Code != "invalid_arguments" {
		t.Fatalf("a text one byte over = %+v", out)
	}
	if out := call("operator", "worker.message", `{"binding_id":"`+bindingID+`","text":"other","idempotency_key":"k-operator"}`); out.Code != "idempotency_conflict" {
		t.Fatalf("conflict = %+v", out)
	}
	if out := call("operator", "worker.message-cancel", `{"turn_id":"trn_00000000000000000000000004"}`); out.Code != "not_found" {
		t.Fatalf("unknown = %+v", out)
	}
	if out := call("operator", "worker.message-cancel", `{"turn_id":"bad"}`); out.Code != "invalid_arguments" {
		t.Fatalf("bad id = %+v", out)
	}
	var result MessageResult
	raw, _ := json.Marshal(call("operator", "worker.message", `{"binding_id":"`+bindingID+`","text":"hi there","idempotency_key":"k-operator"}`).Result)
	if err := json.Unmarshal(raw, &result); err != nil || !result.Replayed || result.Turn.Delivery != "queued" || result.Turn.State != "pending" {
		t.Fatalf("replay = %s %v", raw, err)
	}
	if out := call("operator", "worker.message-cancel", `{"turn_id":"`+result.Turn.TurnID+`"}`); out.Terminal != "succeeded" {
		t.Fatalf("cancel = %+v", out)
	}
	if out := call("operator", "worker.message-cancel", `{"turn_id":"`+result.Turn.TurnID+`"}`); out.Terminal != "succeeded" {
		t.Fatalf("a repeat cancel is a no-op = %+v", out)
	}
	if out := call("operator", "worker.message-discard", `{"turn_id":"`+result.Turn.TurnID+`"}`); out.Code != "state_conflict" {
		t.Fatalf("discard of a cancelled message = %+v", out)
	}
}

func TestSteerOperationThroughHandler(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
		}
		return busy(request)
	}
	message := send(t, manager, bindingID, "steer through handler", "send")
	handler := Handler{Queries: manager.store, Mutator: &mutationRecorder{}, Messages: manager}
	args := `{"turn_id":"` + message.Turn.TurnID + `","idempotency_key":"steer"}`
	commandFor := func(role string) teamup.Command {
		value := command("worker.message-steer", true, args)
		value.RequesterRole, value.RequesterMember = role, author
		return value
	}
	if out := handler.Handle(authorizedContext(), commandFor("agent")); out.Code != "forbidden" {
		t.Fatalf("agent = %+v", out)
	}
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "busy", ActiveTurnID: nativeTurn}
		}
		return codexdriver.Response{Version: codexdriver.ProtocolVersion, Outcome: "succeeded", ActiveTurnID: nativeTurn, ReceiptState: "steered"}
	}
	if out := handler.Handle(authorizedContext(), commandFor("coordinator")); out.Terminal != "succeeded" {
		t.Fatalf("coordinator = %+v", out)
	}
}

var _ = store.ErrNotFound

// A paused worker keeps its messages waiting: nothing is submitted until the
// pause is released, and nothing is lost.
func TestPausedWorkerKeepsMessagesWaiting(t *testing.T) {
	manager, _, _, _, pausing := pausingCodexTask(t)
	manager.SetMemberDirectory(directory{author: "Alice"})
	manager.mu.Lock()
	control := manager.controls[pausing.BindingID]
	plane := &codexPlane{CodexControlPlane: control.plane, answer: started}
	control.plane = plane
	manager.mu.Unlock()
	waiting := send(t, manager, pausing.BindingID, "while paused", "k1")
	manager.dispatchDirectNow(authorizedContext(), pausing.BindingID)
	if waiting.Turn.State != "pending" || len(plane.sent()) != 0 {
		t.Fatalf("a paused worker was sent a message: %+v sent=%d", waiting.Turn, len(plane.sent()))
	}
	if text, state := payloadKept(t, manager, waiting.Turn.TurnID); text != "while paused" || state != "queued" {
		t.Fatalf("%q %q", text, state)
	}
}

// A thread that reads busy is not even attempted: the message stays queued and
// is never committed as attempting, so a crash cannot make it look sent.
func TestCodexBusyThreadIsNotAttemptedAtAll(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Outcome: "succeeded", Status: "busy"}
		}
		return started(request)
	}
	waiting := send(t, manager, bindingID, "later", "k1")
	manager.dispatchDirectNow(authorizedContext(), bindingID)
	if len(plane.sent()) != 0 {
		t.Fatalf("a start went to a busy thread: %+v", plane.sent())
	}
	if _, state := payloadKept(t, manager, waiting.Turn.TurnID); state != "queued" {
		t.Fatalf("attempt state = %q", state)
	}
	plane.mu.Lock()
	plane.answer = started
	plane.mu.Unlock()
	manager.dispatchDirectNow(authorizedContext(), bindingID)
	if turn := mustTurn(t, manager, waiting.Turn.TurnID); turn.State != turnlog.StateSubmitted || len(plane.sent()) != 1 {
		t.Fatalf("%+v sent=%d", turn, len(plane.sent()))
	}
}

// The background pass retries what waits and sends it once the harness can
// take it, without the caller asking again.
func TestBackgroundPassSubmitsAWaitingMessageWhenTheHarnessIsReady(t *testing.T) {
	previous := directPassInterval
	directPassInterval = 10 * time.Millisecond
	defer func() { directPassInterval = previous }()
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = busy
	waiting := send(t, manager, bindingID, "later", "k1")
	if waiting.Turn.State != "pending" {
		t.Fatal(waiting.Turn.State)
	}
	plane.mu.Lock()
	plane.answer = started
	plane.mu.Unlock()
	ctx, cancel := context.WithCancel(authorizedContext())
	done := make(chan struct{})
	go func() { manager.RunDirectDispatcher(ctx); close(done) }()
	deadline := time.Now().Add(3 * time.Second)
	for mustTurn(t, manager, waiting.Turn.TurnID).State != turnlog.StateSubmitted {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("the waiting message was never submitted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
}

// The operations' results satisfy the manifest's published result schemas, for
// a waiting, a taken and an uncertain message.
func TestDirectMessageResultsSatisfyThePublishedSchemas(t *testing.T) {
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = busy
	waiting := send(t, manager, bindingID, "a", "k1")
	validateAgainst(t, manifestResultSchema(t, "worker.message"), waiting)
	plane.answer = func(r codexdriver.Request) codexdriver.Response {
		return codexdriver.Response{Version: codexdriver.ProtocolVersion, InputID: r.InputID, Outcome: "outcome_unknown", Code: "native_outcome_unknown", Summary: "lost"}
	}
	unsure := send(t, manager, bindingID, "b", "k2")
	validateAgainst(t, manifestResultSchema(t, "worker.message-resend"), unsure)
	plane.answer = started
	taken := send(t, manager, bindingID, "c", "k3")
	validateAgainst(t, manifestResultSchema(t, "worker.message"), taken)
	steered := taken
	steered.Turn.SteeredInto = nativeTurn
	validateAgainst(t, manifestResultSchema(t, "worker.message-steer"), steered)
	plane.answer = busy
	last := send(t, manager, bindingID, "d", "k4")
	cancelled, err := manager.CancelMessage(authorizedContext(), alice(), operations.MessageTurnInput{TurnID: last.Turn.TurnID})
	if err != nil {
		t.Fatal(err)
	}
	validateAgainst(t, manifestResultSchema(t, "worker.message-cancel"), cancelled)
	if err := manifestResultSchema(t, "worker.message").Validate(map[string]any{"binding_id": "bnd_x", "replayed": false}); err == nil {
		t.Fatal("the published schema accepted a result with no turn")
	}
}

// threadFake is a Codex thread the real delivery driver talks to.
type threadFake struct {
	mu     sync.Mutex
	active bool
	starts int
}

func (f *threadFake) Read(_ context.Context, threadID string, _ bool) (codex.Thread, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	thread := codex.Thread{ID: threadID, Status: codex.ThreadStatus{Type: "idle"}}
	if f.active {
		thread.Status.Type = "active"
		thread.Turns = []codex.Turn{{ID: nativeTurn, Status: "inProgress"}}
	}
	return thread, nil
}
func (f *threadFake) Steer(context.Context, string, string, string, string) (codex.SteerReceipt, error) {
	return codex.SteerReceipt{}, errors.New("a direct message must never steer")
}
func (f *threadFake) StartTurn(_ context.Context, threadID, _, _ string) (codex.Turn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	return codex.Turn{ID: nativeTurn, Status: "inProgress"}, nil
}

// With the real delivery driver and the real store as its recorder: a busy
// thread leaves one waiting record with its text (the driver must not make a
// second record or end the first), and an idle one takes the message as a new
// turn, once, with the text gone.
func TestRealCodexDriverKeepsOneRecordThroughBusyThenAdmission(t *testing.T) {
	manager, bindingID := spawnedCodex(t)
	manager.SetMemberDirectory(directory{author: "Alice"})
	thread := &threadFake{active: true}
	driver, err := codexdriver.New(bindingID, thread)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	driver.SetRecorder(manager.store, ctx)
	manager.mu.Lock()
	control := manager.controls[bindingID]
	control.plane = &codexPlane{CodexControlPlane: control.plane, answer: nil}
	plane := control.plane.(*codexPlane)
	manager.mu.Unlock()
	plane.answer = func(r codexdriver.Request) codexdriver.Response { return driver.ExecuteDirect(context.Background(), r) }

	message := send(t, manager, bindingID, "through the real driver", "k1")
	turns, err := manager.store.ListTurns(authorizedContext(), bindingID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var direct []turnlog.Turn
	for _, turn := range turns {
		if turn.Trigger != turnlog.TriggerOnboarding {
			direct = append(direct, turn)
		}
	}
	if len(direct) != 1 || direct[0].TurnID != message.Turn.TurnID || direct[0].State != turnlog.StatePending {
		t.Fatalf("while busy: %+v", direct)
	}
	if text, state := payloadKept(t, manager, message.Turn.TurnID); text != "through the real driver" || state != "queued" {
		t.Fatalf("%q %q", text, state)
	}
	thread.mu.Lock()
	thread.active = false
	thread.mu.Unlock()
	// The driver does not keep a busy answer as the input's final one: the retry
	// under the same input ID reaches the thread, once.
	manager.dispatchDirectNow(authorizedContext(), bindingID)
	taken := mustTurn(t, manager, message.Turn.TurnID)
	thread.mu.Lock()
	starts := thread.starts
	thread.mu.Unlock()
	if taken.State != turnlog.StateSubmitted || taken.NativeTurnID != nativeTurn || starts != 1 {
		t.Fatalf("%+v starts=%d", taken, starts)
	}
	if text, state := payloadKept(t, manager, message.Turn.TurnID); text != "through the real driver" || state != turnlog.AttemptAdmitted {
		t.Fatalf("admission lost custody before correlation: %q %q", text, state)
	}
	all, _ := manager.store.ListTurns(authorizedContext(), bindingID, 0, 50)
	directs := 0
	for _, turn := range all {
		if turn.Trigger == turnlog.TriggerDirect || turn.NativeInputID == message.Turn.NativeInputID {
			directs++
		}
	}
	if directs != 1 {
		t.Fatalf("the driver made %d records for one message", directs)
	}
}

// A failed thread (native systemError) is startable: a direct message, queued or steered as the head, starts a turn
// instead of being missed as state_unknown.
func TestDirectMessageStartsATurnFromAFailedThread(t *testing.T) {
	failed := func(request codexdriver.Request) codexdriver.Response {
		if request.MethodID == codexdriver.StatusMethodID {
			return codexdriver.Response{Version: codexdriver.ProtocolVersion, Status: "failed", FailedTurnID: nativeTurn, Code: "serverOverloaded"}
		}
		return started(request)
	}
	manager, bindingID, plane := codexMessaging(t)
	plane.answer = failed
	sent := send(t, manager, bindingID, "after the failure", "failed-send")
	if sent.Turn.State != string(turnlog.StateSubmitted) {
		t.Fatalf("a send to a failed thread = %+v", sent.Turn)
	}
	if got := plane.sent(); len(got) == 0 || got[len(got)-1].MethodID != codexdriver.StartTurnMethodID {
		t.Fatalf("requests = %+v", got)
	}

	manager, bindingID, plane = codexMessaging(t)
	plane.answer = busy
	head := send(t, manager, bindingID, "queued while busy", "queued-send")
	plane.answer = failed
	result, err := manager.SteerMessage(authorizedContext(), alice(), operations.MessageSteerInput{TurnID: head.Turn.TurnID, IdempotencyKey: "steer-failed"})
	if err != nil || result.Turn.State != string(turnlog.StateSubmitted) || result.Turn.SteeredInto != "" {
		t.Fatalf("a head promoted on a failed thread = %+v, %v", result, err)
	}
	if got := plane.sent(); got[len(got)-1].MethodID != codexdriver.StartTurnMethodID {
		t.Fatalf("requests = %+v", got)
	}
}

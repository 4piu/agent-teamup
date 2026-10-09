package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type persistentFakeRoom struct {
	fakeRoom
	pending    []connectorchat.DeliveryDocument
	started    connectorchat.StartedInput
	items      []connectorchat.InputMessage
	finished   []connectorchat.FinishInputRequest
	finishErr  error
	startErr   error
	keys       []string
	starts     []connectorchat.StartInputRequest
	statuses   []localroom.AgentStatus
	generation uint64
}

func TestRetiredReplyReturnsReinstallErrorWithoutRoomUse(t *testing.T) {
	response := handleBridgeRequest(context.Background(), nil, &bridgeState{}, bridgeFrame{Version: 1, Kind: "request", ID: "retired", Method: "chat.reply", Payload: json.RawMessage(`{}`)})
	if response.Error == nil || response.Error.Code != "unsupported_method" || !strings.Contains(response.Error.Message, "reinstall") || response.ID != "retired" {
		t.Fatalf("retired method response = %+v", response)
	}
}

func (*persistentFakeRoom) EnsureConnected(context.Context) error { return nil }
func (r *persistentFakeRoom) PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error) {
	return r.pending, nil
}
func (r *persistentFakeRoom) InputTransport() connectorchat.InputTransport { return r }
func (r *persistentFakeRoom) SessionGeneration() uint64                    { return r.generation }
func (r *persistentFakeRoom) StartInput(_ context.Context, key string, start connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	r.keys = append(r.keys, key)
	r.starts = append(r.starts, start)
	if r.startErr == nil && start.Kind == "live" && r.started.Input.Kind == "backlog" {
		return connectorchat.StartedInput{}, inputStartFailure("input_not_ready")
	}
	return r.started, r.startErr
}

type inputStartFailure string

func (err inputStartFailure) Error() string        { return string(err) }
func (err inputStartFailure) APIErrorCode() string { return string(err) }
func (r *persistentFakeRoom) InputMessages(_ context.Context, id string, after int64, limit int) (connectorchat.InputMessagePage, error) {
	page := connectorchat.InputMessagePage{InputID: id}
	end := int(after) + limit
	if end > len(r.items) {
		end = len(r.items)
	}
	page.Messages = r.items[after:end]
	if end < len(r.items) {
		next := int64(end)
		page.NextAfterIndex = &next
	}
	return page, nil
}
func (r *persistentFakeRoom) FinishInput(_ context.Context, id string, proof connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	r.finished = append(r.finished, proof)
	input := connectorchat.DeliveryInput{ID: id, State: "finished", Receipt: &connectorchat.InputReceipt{Outcome: proof.Outcome, Boundary: proof.Boundary}}
	return connectorchat.FinishedInput{Input: input}, r.finishErr
}
func (r *persistentFakeRoom) UpdateStatus(_ context.Context, status localroom.AgentStatus) error {
	r.statuses = append(r.statuses, status)
	return nil
}

func inputRoom(kind, priority string, count int) *persistentFakeRoom {
	r := &persistentFakeRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1, NativeSubject: testSessionID}}, generation: 1}
	r.started.Input = &connectorchat.DeliveryInput{ID: "inp_test", Kind: kind, Priority: priority, State: "executing", Revision: 2, DeliveryCount: count}
	for i := 0; i < count; i++ {
		delivery := connectorchat.DeliveryDocument{ID: fmt.Sprintf("del_%d", i+1), Priority: priority, State: "pending", Revision: 1}
		r.pending = append(r.pending, delivery)
		message := connectorchat.DeliveryMessage{ID: fmt.Sprintf("msg_%d", i+1), SenderMemberID: "mem_sender", ChannelID: "chn_global", Priority: priority, RecipientIDs: []string{"mem_00000000000000000000000004"}, CreatedAt: time.Date(2026, 10, 2, 0, 0, i, 0, time.UTC)}
		message.Content.Format, message.Content.Text = "text/plain", fmt.Sprintf("original message %d", i+1)
		r.items = append(r.items, connectorchat.InputMessage{Index: int64(i + 1), DeliveryID: delivery.ID, Message: message})
	}
	return r
}

func TestRunBridgeBindsExactPluginIdentityAndServesPersistentTools(t *testing.T) {
	root, err := canonicalDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d,"child_generation":1}}`, testSessionID, root, os.Getppid())
	input := strings.NewReader(hello + "\n" + `{"version":1,"kind":"request","id":"identity","method":"bridge.identity","payload":{}}` + "\n" + `{"version":1,"kind":"request","id":"status","method":"chat.status","payload":{}}` + "\n" + `{"version":1,"kind":"goodbye"}` + "\n")
	r := &persistentFakeRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 7, NativeSubject: testSessionID}}}
	var out bytes.Buffer
	err = runBridge(context.Background(), input, &out, func(_ context.Context, subject, _ string) (persistentRoom, error) {
		if subject != testSessionID {
			t.Errorf("subject=%s", subject)
		}
		return r, nil
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	decoder := newBridgeDecoder(&out)
	var ready bridgeFrame
	if err := decoder.decode(&ready); err != nil {
		t.Fatal(err)
	}
	if ready.Kind != "event" || ready.Method != "bridge.ready" || r.closed != 1 {
		t.Fatalf("ready=%+v closed=%d", ready, r.closed)
	}
	results := map[string]map[string]any{}
	for i := 0; i < 2; i++ {
		var frame bridgeFrame
		if err := decoder.decode(&frame); err != nil {
			t.Fatal(err)
		}
		if frame.Error != nil {
			t.Fatal(frame.Error)
		}
		var result map[string]any
		if err := json.Unmarshal(frame.Payload, &result); err != nil {
			t.Fatal(err)
		}
		results[frame.ID] = result
	}
	if results["identity"]["native_subject"] != testSessionID || results["status"]["member_id"] != "mem_00000000000000000000000004" {
		t.Fatalf("results=%+v", results)
	}
	if results["identity"]["authority_epoch"] != float64(r.attachment.AuthorityEpoch) {
		t.Fatalf("identity lost epoch: %+v", results["identity"])
	}
	if _, exists := results["status"]["delivery_methods"]; exists {
		t.Fatal("sender-facing native selector leaked")
	}
}

func TestRunBridgeRejectsWrongLauncher(t *testing.T) {
	root, err := canonicalDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d,"child_generation":1}}`, testSessionID, root, os.Getppid()+1)
	err = runBridge(context.Background(), strings.NewReader(hello+"\n"), io.Discard, func(context.Context, string, string) (persistentRoom, error) {
		t.Fatal("factory called")
		return nil, nil
	}, false)
	if err == nil || !strings.Contains(err.Error(), "launcher") {
		t.Fatalf("error=%v", err)
	}
}

func TestBridgeWholePagedBacklogAndPriorityReceipts(t *testing.T) {
	for _, priority := range []string{"normal", "priority"} {
		t.Run(priority, func(t *testing.T) {
			kind, count, activity := "backlog", 205, "idle"
			if priority == "priority" {
				kind, count, activity = "live", 1, "busy"
			}
			r := inputRoom(kind, priority, count)
			state := newBridgeState()
			state.activity = activity
			claim, err := state.claim(context.Background(), r)
			if err != nil {
				t.Fatal(err)
			}
			value := claim["input"].(map[string]any)
			prompt := value["prompt"].(string)
			if !strings.Contains(prompt, fmt.Sprintf("original message %d", count)) || strings.Count(prompt, "Accepted at:") != count {
				t.Fatal("input was truncated or lost original metadata")
			}
			if r.starts[0].Kind != "live" || r.starts[len(r.starts)-1].Kind != kind {
				t.Fatalf("start=%+v", r.starts)
			}
			delivery, boundary := "queue", "native_queue"
			if priority == "priority" {
				delivery, boundary = "steer", "steered"
			}
			if value["delivery"] != delivery {
				t.Fatalf("route=%+v", value)
			}
			if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
				t.Fatal(err)
			}
			proof := nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "succeeded", NativeMessageID: value["native_message_id"].(string), Delivery: delivery}
			if err := state.finish(context.Background(), r, proof); err != nil {
				t.Fatal(err)
			}
			if len(r.finished) != 1 || r.finished[0].Boundary != boundary || r.finished[0].Outcome != "succeeded" {
				t.Fatalf("proofs=%+v", r.finished)
			}
			if priority == "priority" && (r.finished[0].PriorityResult == nil || r.finished[0].PriorityResult.Outcome != "applied") {
				t.Fatalf("priority=%+v", r.finished[0])
			}
		})
	}
}

func TestBridgeDeliveryLossRespectsEffectFence(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(fmt.Sprint(started), func(t *testing.T) {
			r := inputRoom("backlog", "normal", 1)
			state := newBridgeState()
			if _, err := state.claim(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			if started {
				if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
					t.Fatal(err)
				}
			}
			state.settle(r)
			want := "failed"
			if started {
				want = "outcome_unknown"
			}
			if len(r.finished) != 1 || r.finished[0].Outcome != want {
				t.Fatalf("proofs=%+v", r.finished)
			}
		})
	}
}

func TestBridgeRejectsSuccessBeforeEffectAndMismatchedReceipt(t *testing.T) {
	r := inputRoom("backlog", "normal", 1)
	state := newBridgeState()
	if _, err := state.claim(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	proof := nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "succeeded", NativeMessageID: state.active.NativeMessageID, Delivery: "queue"}
	if err := state.finish(context.Background(), r, proof); err == nil {
		t.Fatal("success before effect accepted")
	}
	if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
		t.Fatal(err)
	}
	proof.NativeMessageID = "msg_wrong"
	if err := state.finish(context.Background(), r, proof); err == nil {
		t.Fatal("mismatched receipt accepted")
	}
	if err := state.finish(context.Background(), r, nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "failed"}); err == nil {
		t.Fatal("post-invocation failure claimed no effect")
	}
}

func TestBridgeRequiresInterruptReceiptForCompositeSuccess(t *testing.T) {
	r := inputRoom("live", "priority", 1)
	state := newBridgeState()
	state.activity = "busy"
	if _, err := state.claim(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	state.active.Operation = "interrupt_and_steer"
	if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
		t.Fatal(err)
	}
	proof := nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "succeeded", NativeMessageID: state.active.NativeMessageID, Delivery: "steer"}
	if err := state.finish(context.Background(), r, proof); err == nil {
		t.Fatal("composite success missing interrupt receipt accepted")
	}
	value := true
	proof.Interrupted = &value
	if err := state.finish(context.Background(), r, proof); err != nil {
		t.Fatal(err)
	}
	if r.finished[0].Boundary != "interrupted_and_accepted" {
		t.Fatalf("proof=%+v", r.finished[0])
	}
}

func TestBridgeCompositeNoInterruptDoesNotInventInterruptEffect(t *testing.T) {
	r := inputRoom("live", "priority", 1)
	state := newBridgeState()
	state.activity = "busy"
	if _, err := state.claim(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	state.active.Operation = "interrupt_and_steer"
	if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
		t.Fatal(err)
	}
	interrupted := false
	proof := nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "succeeded", NativeMessageID: state.active.NativeMessageID, Delivery: "steer", Interrupted: &interrupted}
	if err := state.finish(context.Background(), r, proof); err != nil {
		t.Fatal(err)
	}
	if r.finished[0].Boundary != "steered" || r.finished[0].PriorityResult.Action != "steer" || r.finished[0].PriorityResult.Outcome != "applied" {
		t.Fatalf("invented interruption: %+v", r.finished[0])
	}
}

func TestBridgePriorityFailuresReportTheActualAttemptedAction(t *testing.T) {
	for _, operation := range []string{"steer", "interrupt_and_steer"} {
		for _, nativeOutcome := range []string{"failed", "outcome_unknown"} {
			t.Run(operation+"/"+nativeOutcome, func(t *testing.T) {
				r := inputRoom("live", "priority", 1)
				state := newBridgeState()
				state.activity = "busy"
				if _, err := state.claim(context.Background(), r); err != nil {
					t.Fatal(err)
				}
				state.active.Operation = operation
				if nativeOutcome == "outcome_unknown" {
					if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
						t.Fatal(err)
					}
				}
				if err := state.finish(context.Background(), r, nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: nativeOutcome}); err != nil {
					t.Fatal(err)
				}
				action, outcome := "steer", "not_applied"
				if operation == "interrupt_and_steer" {
					action = "interrupt"
				}
				if nativeOutcome == "outcome_unknown" {
					outcome = "unknown"
				}
				if r.finished[0].PriorityResult.Action != action || r.finished[0].PriorityResult.Outcome != outcome {
					t.Fatalf("priority=%+v", r.finished[0])
				}
			})
		}
	}
}

func TestBridgeKeepsExactNativeSuccessAcrossTerminalWriteFailure(t *testing.T) {
	r := inputRoom("backlog", "normal", 1)
	r.finishErr = errors.New("lost core finish reply")
	state := newBridgeState()
	if _, err := state.claim(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
		t.Fatal(err)
	}
	proof := nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "succeeded", NativeMessageID: state.active.NativeMessageID, Delivery: "queue"}
	if err := state.finish(context.Background(), r, proof); err == nil {
		t.Fatal("lost reply not returned")
	}
	if err := state.finish(context.Background(), r, nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "outcome_unknown"}); err == nil {
		t.Fatal("exact success replaced")
	}
	r.finishErr = nil
	claim, err := state.claim(context.Background(), r)
	if err != nil || claim["input"] != nil {
		t.Fatalf("proof retry=%+v %v", claim, err)
	}
	if err := state.finish(context.Background(), r, proof); err != nil {
		t.Fatalf("lost private finish ack replay=%v", err)
	}
	if len(r.finished) != 2 || r.finished[1].Outcome != "succeeded" || len(r.starts) != 2 {
		t.Fatalf("native repeated or proof changed: %+v", r.finished)
	}
}

func TestBridgeLostStartReplyRetainsKeyAndReplayedInput(t *testing.T) {
	r := inputRoom("live", "normal", 1)
	state := newBridgeState()
	r.startErr = errors.New("lost reply")
	if _, err := state.claim(context.Background(), r); err == nil {
		t.Fatal("lost start not returned")
	}
	r.startErr = nil
	r.started.IdempotencyReplayed = true
	claim, err := state.claim(context.Background(), r)
	if err != nil || claim["input"] == nil {
		t.Fatalf("claim=%+v err=%v", claim, err)
	}
	if len(r.keys) != 2 || r.keys[0] != r.keys[1] {
		t.Fatalf("keys=%v", r.keys)
	}
}

func TestBridgeActualSessionReplacementRevokesOldInput(t *testing.T) {
	r := inputRoom("backlog", "normal", 1)
	state := newBridgeState()
	if _, err := state.claim(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	r.generation++
	if err := state.beginEffect(r, state.generation, "inp_test"); err == nil {
		t.Fatal("old logical session permitted native invocation")
	}
}

func TestBridgeNativeStatusUsesEvidenceNotAttachment(t *testing.T) {
	r := &persistentFakeRoom{}
	state := newBridgeState()
	if state.activity != "unknown" {
		t.Fatal("attachment implied idle")
	}
	for _, kind := range []string{"working", "idle", "unknown"} {
		_, err := dispatchBridgeRequest(context.Background(), r, state, "session.signal", json.RawMessage(fmt.Sprintf(`{"kind":%q}`, kind)))
		if err != nil {
			t.Fatal(err)
		}
	}
	if r.statuses[0].Status != "busy" || r.statuses[0].ObservedAt == nil || r.statuses[1].Status != "idle" || r.statuses[2].Status != "unknown" || r.statuses[2].ObservedAt != nil {
		t.Fatalf("status=%+v", r.statuses)
	}
}

func TestBridgeDecoderRejectsTruncatedAndOversizedFrames(t *testing.T) {
	var frame bridgeFrame
	if err := newBridgeDecoder(strings.NewReader(`{"version":1}`)).decode(&frame); !errors.Is(err, errTruncatedFrame) {
		t.Fatalf("truncated=%v", err)
	}
	if err := newBridgeDecoder(strings.NewReader(strings.Repeat("x", maximumFrameBytes+1) + "\n")).decode(&frame); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("oversized=%v", err)
	}
}

func TestBridgeWholeNativeInputIsNotAnArbitraryToolFrameLimit(t *testing.T) {
	value := map[string]any{"input": map[string]any{"generation": "g", "input_id": "inp_test", "prompt": strings.Repeat("x", maximumFrameBytes+1), "native_message_id": "msg_test", "delivery": "queue", "operation": "queue"}}
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := newBridgeEncoder(&out).encode(bridgeFrame{Version: 1, Kind: "response", ID: "r", Payload: payload}); err != nil {
		t.Fatalf("complete native input rejected=%v", err)
	}
	value["messages"] = []any{}
	payload, _ = json.Marshal(value)
	if err := newBridgeEncoder(io.Discard).encode(bridgeFrame{Version: 1, Kind: "response", ID: "r", Payload: payload}); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("ordinary response bound bypassed=%v", err)
	}
}

// An exact steer receipt whose promotion was never observed settles as an
// unknown outcome that keeps the receipt as correlation, and keeps a proved
// interruption applied.
func TestBridgeUnconfirmedSteerKeepsReceiptAndProvedInterrupt(t *testing.T) {
	yes, no := true, false
	for name, test := range map[string]struct {
		operation       string
		interrupted     *bool
		action, outcome string
		summaryFragment string
	}{
		"steer":                  {"steer", nil, "steer", "unknown", "did not confirm promoting"},
		"interrupt applied":      {"interrupt_and_steer", &yes, "interrupt", "applied", "applied the interrupt"},
		"interrupt with no task": {"interrupt_and_steer", &no, "steer", "unknown", "no active task to interrupt"},
	} {
		t.Run(name, func(t *testing.T) {
			r := inputRoom("live", "priority", 1)
			state := newBridgeState()
			state.activity = "busy"
			if _, err := state.claim(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			state.active.Operation = test.operation
			if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
				t.Fatal(err)
			}
			native := state.active.NativeMessageID
			proof := nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "steer_unconfirmed", NativeMessageID: native, Delivery: "steer", Interrupted: test.interrupted}
			if err := state.finish(context.Background(), r, proof); err != nil {
				t.Fatal(err)
			}
			got := r.finished[0]
			if got.Outcome != "outcome_unknown" || got.Boundary != "unknown" || got.NativeCorrelation == nil || *got.NativeCorrelation != native ||
				got.Reason == nil || got.Reason.Code != "native_steer_unconfirmed" || !strings.Contains(got.Reason.Summary, test.summaryFragment) ||
				got.PriorityResult == nil || got.PriorityResult.Action != test.action || got.PriorityResult.Outcome != test.outcome {
				t.Fatalf("proof=%+v reason=%+v priority=%+v", got, got.Reason, got.PriorityResult)
			}
			// The identical terminal repeats; a conflicting one is rejected.
			if err := state.finish(context.Background(), r, proof); err != nil {
				t.Fatalf("identical repeat rejected: %v", err)
			}
			conflict := proof
			conflict.Outcome = "outcome_unknown"
			conflict.NativeMessageID, conflict.Delivery, conflict.Interrupted = "", "", nil
			if err := state.finish(context.Background(), r, conflict); err == nil {
				t.Fatal("a generic unknown replaced the unconfirmed steer")
			}
			if test.interrupted != nil {
				flipped := !*test.interrupted
				conflict = proof
				conflict.Interrupted = &flipped
				if err := state.finish(context.Background(), r, conflict); err == nil {
					t.Fatal("a conflicting interrupt value was accepted")
				}
			}
			if len(r.finished) != 1 {
				t.Fatalf("core proofs=%d, want 1", len(r.finished))
			}
		})
	}
}

func TestBridgeRejectsMismatchedUnconfirmedSteer(t *testing.T) {
	yes := true
	for name, mutate := range map[string]func(*bridgeState, *nativeFinishInput){
		"queue operation":      func(state *bridgeState, _ *nativeFinishInput) { state.active.Operation = "queue" },
		"mismatched native ID": func(_ *bridgeState, proof *nativeFinishInput) { proof.NativeMessageID = "msg_other" },
		"queue delivery":       func(_ *bridgeState, proof *nativeFinishInput) { proof.Delivery = "queue" },
		"extra interrupted":    func(_ *bridgeState, proof *nativeFinishInput) { proof.Interrupted = &yes },
		"missing interrupted":  func(state *bridgeState, _ *nativeFinishInput) { state.active.Operation = "interrupt_and_steer" },
		"effect never started": nil,
	} {
		t.Run(name, func(t *testing.T) {
			r := inputRoom("live", "priority", 1)
			state := newBridgeState()
			state.activity = "busy"
			if _, err := state.claim(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			state.active.Operation = "steer"
			if mutate != nil {
				if err := state.beginEffect(r, state.generation, "inp_test"); err != nil {
					t.Fatal(err)
				}
			}
			proof := nativeFinishInput{Generation: state.generation, InputID: "inp_test", Outcome: "steer_unconfirmed", NativeMessageID: state.active.NativeMessageID, Delivery: "steer"}
			if mutate != nil {
				mutate(state, &proof)
			}
			if err := state.finish(context.Background(), r, proof); err == nil || len(r.finished) != 0 {
				t.Fatalf("accepted: err=%v proofs=%+v", err, r.finished)
			}
		})
	}
}

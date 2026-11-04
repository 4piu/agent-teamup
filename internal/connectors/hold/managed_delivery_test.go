package hold

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
)

type managedPortStore struct {
	paused  bool
	port    localroom.DeliveryPort
	started chan struct{}
	changes int
}

func (s *managedPortStore) OwnMember() connectorchat.Member {
	return connectorchat.Member{Membership: "active", MailPaused: s.paused}
}
func (s *managedPortStore) StartDelivery(p localroom.DeliveryPort) error {
	s.port = p
	if s.started != nil {
		close(s.started)
	}
	return nil
}
func (s *managedPortStore) DeliveryChanged()                                          { s.changes++ }
func (s *managedPortStore) IsCurrentSession(uint64) bool                              { return true }
func (s *managedPortStore) UpdateStatus(context.Context, localroom.AgentStatus) error { return nil }

func managedPortFixture(t *testing.T, activity string) (*managedWakePump, *managedPortStore, *bytes.Buffer) {
	t.Helper()
	store := &managedPortStore{}
	var body bytes.Buffer
	stream := &managedStream{pending: map[uint64]chan managedFrame{}}
	methods := map[string]ManagedMethod{
		"start": {MethodID: "fixture/prompt", NativeAction: "start", ResponseKind: "terminal_prompt"},
		"steer": {MethodID: "fixture/steer", NativeAction: "steer", ResponseKind: "terminal_prompt"},
		"queue": {MethodID: "fixture/queue", NativeAction: "queue", ResponseKind: "queued"},
	}
	stream.encode = func(frame managedFrame) error {
		e := json.NewEncoder(&body)
		e.SetEscapeHTML(false)
		if err := e.Encode(frame); err != nil {
			return err
		}
		receipt := managedFrame{ID: frame.ID, InputID: frame.InputID, Outcome: "succeeded", StopReason: "end_turn"}
		if frame.Method == "fixture/queue" {
			receipt.StopReason = ""
			receipt.Code = "native_message_queued"
		}
		go stream.resolve(receipt)
		return nil
	}
	return newManagedWakePump(store, stream, methods, "Fixture", activity), store, &body
}
func managedPortPrompt(t *testing.T) connectorchat.Prompt {
	t.Helper()
	id, err := identity.Generate("bat")
	if err != nil {
		t.Fatal(err)
	}
	return connectorchat.Prompt{BatchID: id, Text: "Teamup mail: 1 message · batch " + id + "\n\nbody <&>"}
}

func TestManagedDeliveryUsesOneActorPortAndStopsOnRetirement(t *testing.T) {
	pump, store, _ := managedPortFixture(t, "idle")
	store.started = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); pump.run(ctx) }()
	<-store.started
	if store.port != pump {
		t.Fatal("shared actor did not receive the native port")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("port did not retire")
	}
}
func TestManagedDeliveryEncodedSizeMatchesExactSubmittedEnvelope(t *testing.T) {
	pump, _, body := managedPortFixture(t, "idle")
	prompt := managedPortPrompt(t)
	size := pump.EncodedSize(prompt)
	if size <= len(prompt.Text) {
		t.Fatal("native envelope was not measured")
	}
	result := pump.Submit(context.Background(), prompt, false)
	if result.Outcome != localroom.DeliveryAccepted || result.Err != nil {
		t.Fatal(result)
	}
	if size != body.Len() {
		t.Fatalf("planned %d actual %d", size, body.Len())
	}
	var frame managedFrame
	if err := json.Unmarshal(bytes.TrimSpace(body.Bytes()), &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Text != prompt.Text || !strings.HasPrefix(frame.InputID, "inp_") || frame.InputID == prompt.BatchID {
		t.Fatal(frame)
	}
}
func TestManagedDeliveryPauseBusyAndChangedRouteRefuseBeforeWriting(t *testing.T) {
	pump, store, body := managedPortFixture(t, "idle")
	prompt := managedPortPrompt(t)
	_ = pump.EncodedSize(prompt)
	store.paused = true
	if got := pump.Submit(context.Background(), prompt, false); got.Outcome != localroom.DeliveryRefused || body.Len() != 0 {
		t.Fatal(got)
	}
	store.paused = false
	if err := pump.observeStatus(context.Background(), managedFrame{Status: "busy"}); err != nil {
		t.Fatal(err)
	}
	if got := pump.Submit(context.Background(), prompt, true); got.Outcome != localroom.DeliveryRefused || body.Len() != 0 {
		t.Fatal("changed sizing route was submitted", got)
	}
	prompt = managedPortPrompt(t)
	_ = pump.EncodedSize(prompt)
	if got := pump.Submit(context.Background(), prompt, false); got.Outcome != localroom.DeliveryRefused {
		t.Fatal("normal mail steered a busy turn", got)
	}
	if got := pump.Submit(context.Background(), prompt, true); got.Outcome != localroom.DeliveryAccepted {
		t.Fatal(got)
	}
	if pump.Lookup(context.Background(), connectorchat.LandingBatch{}).Outcome != localroom.DeliveryUncertain {
		t.Fatal("unproven restart signal")
	}
}
func TestManagedSupportDoesNotAdvertiseQueuePreferenceAsSteering(t *testing.T) {
	support, _, err := managedNativeMethods([]ManagedMethod{{MethodID: "fixture/followup", NativeAction: "queue", ResponseKind: "queued", DisplayLabel: "Followup", SuccessBoundary: "Queue accepted"}, {MethodID: "fixture/preference", NativeAction: "steer", ResponseKind: "queued", DisplayLabel: "Preference", SuccessBoundary: "Queue preference accepted"}})
	if err != nil || !support.Queue || support.Steer {
		t.Fatalf("support=%+v err=%v", support, err)
	}
}

// LANDWHOLE L-5: the managed hold reports the managed link's frame limit.
func TestManagedDeliveryReportsThePositiveFrameCapacity(t *testing.T) {
	pump, _, _ := managedPortFixture(t, "")
	if pump.Capacity() != 524288 {
		t.Fatalf("capacity = %d, want the managed link's 524288-byte frame limit", pump.Capacity())
	}
}

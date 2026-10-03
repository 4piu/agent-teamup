package connectorchat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type fixtureInputTransport struct {
	starts      int
	effects     int
	reports     int
	dropStart   bool
	dropFinish  bool
	input       DeliveryInput
	messages    []InputMessage
	proof       FinishInputRequest
	startError  error
	finishError error
}

func (fixture *fixtureInputTransport) StartInput(ctx context.Context, key string, start StartInputRequest) (StartedInput, error) {
	fixture.starts++
	if fixture.startError != nil {
		return StartedInput{}, fixture.startError
	}
	if fixture.dropStart {
		fixture.dropStart = false
		return StartedInput{}, errors.New("lost committed start response")
	}
	copy := fixture.input
	return StartedInput{Input: &copy, IdempotencyReplayed: fixture.starts > 1}, nil
}

type fixtureResponseError string

func (err fixtureResponseError) Error() string        { return string(err) }
func (err fixtureResponseError) APIErrorCode() string { return string(err) }

func TestInputOwnerRetainsUnknownStartButDropsDefiniteRejection(t *testing.T) {
	for _, code := range []string{"internal_error", "input_not_ready"} {
		fixture := inputFixture(1)
		fixture.startError = fixtureResponseError(code)
		var owner InputOwner
		_, err := owner.Execute(context.Background(), fixture, "stable", StartInputRequest{Kind: "backlog"}, func(context.Context, DeliveryInput, []InputMessage) FinishInputRequest {
			t.Fatal("rejected input invoked native")
			return FinishInputRequest{}
		})
		if err == nil {
			t.Fatal("server error hidden")
		}
		_, _, pending := owner.PendingOperation()
		if pending != (code == "internal_error") {
			t.Fatalf("%s pending=%v", code, pending)
		}
	}
}

func TestNewInputOwnerCannotExecuteOldStartKey(t *testing.T) {
	fixture := inputFixture(1)
	fixture.starts = 1
	var owner InputOwner
	if _, err := owner.Execute(context.Background(), fixture, "old-key", StartInputRequest{Kind: "backlog"}, func(context.Context, DeliveryInput, []InputMessage) FinishInputRequest {
		t.Fatal("old native permission reconstructed")
		return FinishInputRequest{}
	}); err == nil {
		t.Fatal("old ownership accepted")
	}
}
func (fixture *fixtureInputTransport) InputMessages(ctx context.Context, id string, after int64, limit int) (InputMessagePage, error) {
	// Use a deliberately small wire page despite the requested maximum.
	end := int(after) + 2
	if end > len(fixture.messages) {
		end = len(fixture.messages)
	}
	page := InputMessagePage{InputID: id, Messages: fixture.messages[int(after):end]}
	if end < len(fixture.messages) {
		next := int64(end)
		page.NextAfterIndex = &next
	}
	return page, nil
}
func (fixture *fixtureInputTransport) FinishInput(ctx context.Context, id string, proof FinishInputRequest) (FinishedInput, error) {
	if fixture.finishError != nil {
		return FinishedInput{}, fixture.finishError
	}
	if ctx.Err() != nil {
		return FinishedInput{}, ctx.Err()
	}
	fixture.reports++
	fixture.proof = proof
	fixture.input.State = "finished"
	fixture.input.Receipt = &InputReceipt{Outcome: proof.Outcome, Boundary: proof.Boundary}
	if fixture.dropFinish {
		fixture.dropFinish = false
		return FinishedInput{}, errors.New("lost committed finish response")
	}
	return FinishedInput{Input: fixture.input, IdempotencyReplayed: fixture.reports > 1}, nil
}

func TestConsumedInputStopsProofRetryWithoutResubmission(t *testing.T) {
	fixture := inputFixture(1)
	fixture.dropFinish = true
	var owner InputOwner
	callback := func(context.Context, DeliveryInput, []InputMessage) FinishInputRequest {
		fixture.effects++
		return FinishInputRequest{Outcome: "succeeded", Boundary: "accepted"}
	}
	if _, err := owner.Execute(context.Background(), fixture, "stable", StartInputRequest{Kind: "backlog"}, callback); err == nil {
		t.Fatal("lost report response hidden")
	}
	fixture.finishError = fixtureResponseError("input_consumed")
	if _, err := owner.Execute(context.Background(), fixture, "stable", StartInputRequest{Kind: "backlog"}, callback); err == nil {
		t.Fatal("erasure hidden")
	}
	if _, _, pending := owner.PendingOperation(); pending {
		t.Fatal("erased input blocks new work")
	}
	if _, _, pending := owner.PendingReport(); pending {
		t.Fatal("erased receipt still needs replay")
	}
	if _, err := owner.Execute(context.Background(), fixture, "stable", StartInputRequest{Kind: "backlog"}, callback); err != nil || fixture.effects != 1 {
		t.Fatalf("erased input resubmitted: effects=%d err=%v", fixture.effects, err)
	}
	next := inputFixture(1)
	next.input.ID = "inp_next"
	if _, err := owner.Execute(context.Background(), next, "next", StartInputRequest{Kind: "backlog"}, callback); err != nil || fixture.effects != 2 {
		t.Fatalf("new input blocked: effects=%d err=%v", fixture.effects, err)
	}
}
func inputFixture(count int) *fixtureInputTransport {
	fixture := &fixtureInputTransport{input: DeliveryInput{ID: "inp_test", RecipientMemberID: "mem_recipient", Kind: "backlog", Priority: "normal", State: "executing", Revision: 1, DeliveryCount: count}}
	for index := 0; index < count; index++ {
		message := DeliveryMessage{ID: fmt.Sprintf("msg_%d", index), ChannelID: "chn_global", SenderMemberID: "mem_sender", RecipientIDs: []string{"mem_recipient"}, Priority: "normal", CreatedAt: time.Date(2026, 10, 2, 12, index, 0, 0, time.UTC)}
		if index == 1 {
			message.Priority = "priority"
		}
		message.Content.Format = "text/plain"
		message.Content.Text = fmt.Sprintf("original full text %d", index)
		fixture.messages = append(fixture.messages, InputMessage{Index: int64(index + 1), DeliveryID: fmt.Sprintf("del_%d", index), Message: message})
	}
	return fixture
}

func TestInputOwnerLostStartAndFinishInvokeNativeOnce(t *testing.T) {
	fixture := inputFixture(5)
	fixture.dropStart = true
	fixture.dropFinish = true
	var owner InputOwner
	callback := func(ctx context.Context, input DeliveryInput, messages []InputMessage) FinishInputRequest {
		fixture.effects++
		if len(messages) != 5 {
			t.Fatalf("native received prefix %d", len(messages))
		}
		rendered, err := RenderDeliveryInput(input, messages)
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range messages {
			if !strings.Contains(rendered, message.Message.Content.Text) {
				t.Fatal("original content omitted")
			}
		}
		return FinishInputRequest{Outcome: "succeeded", Boundary: "accepted"}
	}
	start := StartInputRequest{Kind: "backlog"}
	if _, err := owner.Execute(context.Background(), fixture, "stable", start, callback); err == nil {
		t.Fatal("lost start response hidden")
	}
	if _, err := owner.Execute(context.Background(), fixture, "stable", start, callback); err == nil {
		t.Fatal("lost finish response hidden")
	}
	key, request, ok := owner.PendingReport()
	if !ok || key != "stable" || request != start {
		t.Fatal("exact proof was not retained")
	}
	result, err := owner.Execute(context.Background(), fixture, "stable", start, callback)
	if err != nil || result.Input.State != "finished" || fixture.effects != 1 || fixture.starts != 2 || fixture.reports != 2 {
		t.Fatalf("result=%+v fixture=%+v err=%v", result, fixture, err)
	}
	if _, err = owner.Execute(context.Background(), fixture, "stable", start, callback); err != nil || fixture.effects != 1 || fixture.reports != 2 {
		t.Fatal("completed replay repeated native/report")
	}
	if _, err = owner.Execute(context.Background(), fixture, "stable", StartInputRequest{Kind: "live", DeliveryID: "del_other", ExpectedRevision: 1}, callback); err == nil {
		t.Fatal("conflicting start accepted")
	}
}

func TestInputOwnerReportsAfterCallerCancellationAndSerializes(t *testing.T) {
	fixture := inputFixture(1)
	var owner InputOwner
	ctx, cancel := context.WithCancel(context.Background())
	callback := func(ctx context.Context, input DeliveryInput, messages []InputMessage) FinishInputRequest {
		fixture.effects++
		cancel()
		return FinishInputRequest{Outcome: "succeeded", Boundary: "accepted"}
	}
	result, err := owner.Execute(ctx, fixture, "stable", StartInputRequest{Kind: "backlog"}, callback)
	if err != nil || result.Input.State != "finished" || fixture.reports != 1 {
		t.Fatalf("receipt lost to caller cancellation: %+v %v", result, err)
	}
	var group sync.WaitGroup
	for index := 0; index < 20; index++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := owner.Execute(context.Background(), fixture, "stable", StartInputRequest{Kind: "backlog"}, callback); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	if fixture.effects != 1 {
		t.Fatalf("duplicate native effects=%d", fixture.effects)
	}
}

func TestWholeInputRenderingRetainsOriginalMetadata(t *testing.T) {
	fixture := inputFixture(105)
	messages, err := ReadInputMessages(context.Background(), fixture, fixture.input)
	if err != nil || len(messages) != 105 {
		t.Fatalf("whole input=%d err=%v", len(messages), err)
	}
	rendered, err := RenderDeliveryInput(fixture.input, messages)
	if err != nil || !strings.Contains(rendered, "original full text 104") || !strings.Contains(rendered, "Priority: priority") || !strings.Contains(rendered, "Accepted at: 2026-10-02") {
		t.Fatalf("rendered input incomplete: %v", err)
	}
	if _, err = RenderDeliveryInput(fixture.input, messages[:100]); err == nil {
		t.Fatal("prefix rendering accepted")
	}
}

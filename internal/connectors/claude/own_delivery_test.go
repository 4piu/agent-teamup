package claude

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func ownTestPrompt() connectorchat.Prompt {
	return connectorchat.Prompt{BatchID: "bat_00000000000000000000000001", Text: "Teamup mail: 1 message · batch bat_00000000000000000000000001\n\nbody"}
}

func TestOwnPortAcceptsOnlyCorrelatedRootPromptHook(t *testing.T) {
	prompt := ownTestPrompt()
	entered := make(chan struct{})
	p := newOwnDeliveryPort(testSessionID, "socket", func(_ context.Context, got connectorchat.Prompt) error {
		if got != prompt {
			t.Errorf("submitted = %+v", got)
		}
		close(entered)
		return nil
	})
	result := make(chan localroom.DeliveryResult, 1)
	go func() { result <- p.Submit(context.Background(), prompt, false) }()
	<-entered
	for _, input := range []sessionEventInput{
		{NativeSubject: otherSessionID, Event: "user_prompt_submit", Prompt: ptr(prompt.Text)},
		{NativeSubject: testSessionID, Event: "pre_tool_use", Prompt: ptr(prompt.Text)},
		{NativeSubject: testSessionID, Event: "user_prompt_submit", AgentID: "sub", Prompt: ptr(prompt.Text)},
		{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr("unrelated")},
		{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(strings.ReplaceAll(prompt.Text, prompt.BatchID, prompt.BatchID+"x"))},
		{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr("quoted " + prompt.Text)},
	} {
		p.observe(input)
	}
	select {
	case got := <-result:
		t.Fatalf("uncorrelated hook accepted: %+v", got)
	default:
	}
	p.observe(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(prompt.Text)})
	select {
	case got := <-result:
		if got.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("result = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("matching hook not accepted")
	}
	p.observe(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(prompt.Text)})
}

func TestOwnPortHookCanArriveDuringHandOver(t *testing.T) {
	prompt := ownTestPrompt()
	var p *ownDeliveryPort
	p = newOwnDeliveryPort(testSessionID, "tmux", func(_ context.Context, got connectorchat.Prompt) error {
		p.observe(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(got.Text)})
		return nil
	})
	if got := p.Submit(context.Background(), prompt, false); got.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("result=%+v", got)
	}
}

func TestOwnPortOutcomesAndReplay(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want localroom.DeliveryOutcome
	}{
		{"refused", &DriverError{Operation: "connect-socket", DefiniteNoEffect: true, Cause: errors.New("closed")}, localroom.DeliveryRefused},
		{"uncertain write", &DriverError{Operation: "write-message", OutcomeUnknown: true, Cause: errors.New("closed")}, localroom.DeliveryUncertain},
		{"missing hook", nil, localroom.DeliveryUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newOwnDeliveryPort(testSessionID, "socket", func(context.Context, connectorchat.Prompt) error { return tc.err })
			p.receiptTimeout = time.Millisecond
			if got := p.Submit(context.Background(), ownTestPrompt(), false); got.Outcome != tc.want {
				t.Fatalf("result=%+v", got)
			}
			if p.ReplayMode() != localroom.ReplayNewID || p.Lookup(context.Background(), connectorchat.LandingBatch{}).Outcome != localroom.DeliveryUncertain {
				t.Fatal("wrong replay")
			}
		})
	}
	p := newOwnDeliveryPort(testSessionID, "socket", func(context.Context, connectorchat.Prompt) error { t.Fatal("cancelled call handed over"); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := p.Submit(ctx, ownTestPrompt(), false); got.Outcome != localroom.DeliveryRefused {
		t.Fatalf("cancelled=%+v", got)
	}
}

func TestOwnPortBusyStateCapacityAndTimeout(t *testing.T) {
	for _, route := range []string{"socket", "tmux"} {
		p := newOwnDeliveryPort(testSessionID, route, nil)
		if p.Capacity() != 327680 || p.EncodedSize(ownTestPrompt()) != len(ownTestPrompt().Text) || p.receiptTimeout != 60*time.Second {
			t.Fatal("capacity/timeout")
		}
		if state := p.State(); state.Busy != (route == "socket") || state.CanSteer != (route == "socket") {
			t.Fatalf("unknown state %s=%+v", route, state)
		}
		p.observe(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
		if p.State().Busy {
			t.Fatalf("idle state %s", route)
		}
		p.observe(sessionEventInput{NativeSubject: testSessionID, Event: "pre_tool_use"})
		if p.State().Busy != (route == "socket") {
			t.Fatalf("busy state %s", route)
		}
	}
}
